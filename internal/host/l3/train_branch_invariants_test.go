package l3

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

const (
	branchInvariantsProject = "example/project"
	branchInvariantsTimeout = 30 * time.Second
)

// TestBranchInvariants covers branch-change cascades, idempotent and cross-mode submissions,
// urgent capacity checks, and invalid-state rejections that leave state unchanged.
func TestBranchInvariants(t *testing.T) {
	t.Run("head change voids segment and successors", branchInvariantsHeadChangeCascade)
	t.Run("missing branch voids segment and successors", branchInvariantsMissingBranchCascade)
	t.Run("normal submit replay is idempotent", branchInvariantsNormalIdempotent)
	t.Run("urgent submit replay does not re-void later segment", branchInvariantsUrgentIdempotent)
	t.Run("submit mode conflict names branch in flight", branchInvariantsCrossModeConflict)
	t.Run("other target does not hit idempotent shortcut", branchInvariantsOtherTargetNoShortcut)
	t.Run("same branch new head conflicts and resubmits after cancel", branchInvariantsSameBranchNewHead)
	t.Run("nonlinear and merge commits are rejected", branchInvariantsLinearRejections)
	t.Run("urgent tail and capacity after voiding", branchInvariantsUrgentCapacity)
	t.Run("normal capacity rejection and cancellation", branchInvariantsNormalCapacity)
	t.Run("branch change closes check requests and cancels runs", branchInvariantsBranchChangeCleanup)
	t.Run("commit status failure retry is invalid state", branchInvariantsCommitStatusRetry)
	t.Run("paused target rejects urgent submit", branchInvariantsPausedUrgent)
	t.Run("broken target rejects normal retry", branchInvariantsBrokenRetry)
	t.Run("landed segment cancel is invalid state", branchInvariantsLandedCancel)
	t.Run("voided segment cancel is invalid state", branchInvariantsVoidedCancel)
}

func branchInvariantsHeadChangeCascade(t *testing.T) {
	f, git, base := branchInvariantsStart(t)
	api := &branchInvariantsAPI{t: t, f: f}
	branches := []string{
		"train/main/inv-head-1",
		"train/main/inv-head-2",
		"train/main/inv-head-3",
	}
	heads := make([]string, 0, len(branches))
	previous := base
	for i, branch := range branches {
		head := git.commitFrom(branch, previous, fmt.Sprintf("head segment %d", i+1))
		resp := api.requireSubmit(branchInvariantsSubmitRequest{
			Target:      "main",
			Branch:      branch,
			Head:        head,
			Base:        previous,
			Tag:         fmt.Sprintf("head-%d", i+1),
			RequestedBy: "session-a",
		})
		if resp.SegmentID != int64(i+1) || resp.State != "accepted" || resp.Position != i+1 ||
			resp.VoidedSegments == nil || len(resp.VoidedSegments) != 0 {
			t.Fatalf("submit %d response = %+v, want accepted segment %d at position %d with empty voided_segments", i+1, resp, i+1, i+1)
		}
		heads = append(heads, head)
		previous = head
	}

	rewritten := git.forcePush(branches[0], base, "rewritten first segment")
	branchInvariantsSync(t, f, "main")

	status := f.Status(branchInvariantsProject, "main")
	if status.TargetHead != base || status.NextBase != base || len(status.Segments) != 0 {
		t.Fatalf("status after branch head change = %+v, want target_head=%s next_base=%s with no open segments", status, base, base)
	}
	if remote, ok := f.Repo(branchInvariantsProject).RemoteHead(branches[0]); !ok || remote != rewritten {
		t.Fatalf("remote %s = %q (exists=%t), want rewritten head %s preserved", branches[0], remote, ok, rewritten)
	}
	for i := 1; i < len(branches); i++ {
		if remote, ok := f.Repo(branchInvariantsProject).RemoteHead(branches[i]); !ok || remote != heads[i] {
			t.Fatalf("remote %s = %q (exists=%t), want unchanged %s", branches[i], remote, ok, heads[i])
		}
	}

	page := api.events("main")
	if len(page.Events) != 6 {
		t.Fatalf("events after branch head change cascade = %d, want 6 (3 accepted and 3 voided)", len(page.Events))
	}
	voided := branchInvariantsEventsByType(page.Events, "segment_voided")
	if len(voided) != len(branches) {
		t.Fatalf("segment_voided events = %d, want %d", len(voided), len(branches))
	}
	wantReasons := []string{"branch_changed", "superseded", "superseded"}
	for i, event := range voided {
		id := int64(i + 1)
		if event.SegmentID != id {
			t.Fatalf("voided event %d segment_id = %d, want %d", i, event.SegmentID, id)
		}
		if event.Target != "main" {
			t.Fatalf("voided event %d target = %q, want main", i, event.Target)
		}
		if event.Reason != wantReasons[i] {
			t.Fatalf("segment %d void reason = %q, want %q", id, event.Reason, wantReasons[i])
		}
		if event.NextBase != base {
			t.Fatalf("segment %d void next_base = %q, want common next_base %q", id, event.NextBase, base)
		}
		if event.By != "system" {
			t.Fatalf("segment %d void by = %q, want system", id, event.By)
		}
		if event.ReasonDetail != "" {
			t.Fatalf("segment %d automatic void reason_detail = %q, want empty", id, event.ReasonDetail)
		}
		if event.Branch != branches[i] {
			t.Fatalf("segment %d void branch = %q, want %q", id, event.Branch, branches[i])
		}
		if event.Head != heads[i] {
			t.Fatalf("segment %d void head = %q, want %q", id, event.Head, heads[i])
		}
		state, ended := branchInvariantsSegmentEnded(t, f, id)
		if state != "voided" || !ended {
			t.Fatalf("segment %d row state=%q ended=%t, want voided and ended", id, state, ended)
		}
	}
}

func branchInvariantsMissingBranchCascade(t *testing.T) {
	f, git, base := branchInvariantsStart(t)
	api := &branchInvariantsAPI{t: t, f: f}
	branches := []string{
		"train/main/inv-missing-1",
		"train/main/inv-missing-2",
		"train/main/inv-missing-3",
	}
	heads := make([]string, 0, len(branches))
	previous := base
	for i, branch := range branches {
		head := git.commitFrom(branch, previous, fmt.Sprintf("missing segment %d", i+1))
		resp := api.requireSubmit(branchInvariantsSubmitRequest{
			Target:      "main",
			Branch:      branch,
			Head:        head,
			Base:        previous,
			Tag:         fmt.Sprintf("missing-%d", i+1),
			RequestedBy: "session-a",
		})
		if resp.SegmentID != int64(i+1) || resp.State != "accepted" || resp.Position != i+1 {
			t.Fatalf("submit %d response = %+v, want accepted segment %d at position %d", i+1, resp, i+1, i+1)
		}
		heads = append(heads, head)
		previous = head
	}

	if err := f.Repo(branchInvariantsProject).DeleteRemoteRef(branches[1]); err != nil {
		t.Fatalf("DeleteRemoteRef(%s): %v", branches[1], err)
	}
	branchInvariantsSync(t, f, "main")

	status := f.Status(branchInvariantsProject, "main")
	if status.TargetHead != base {
		t.Fatalf("target_head = %q, want %q", status.TargetHead, base)
	}
	if len(status.Segments) != 1 || status.Segments[0].SegmentID != 1 {
		t.Fatalf("open segments after missing branch = %+v, want only segment 1", status.Segments)
	}
	if status.NextBase != heads[0] {
		t.Fatalf("next_base = %q, want previous open segment head %q", status.NextBase, heads[0])
	}
	if state, ended := branchInvariantsSegmentEnded(t, f, 1); ended || state == "voided" {
		t.Fatalf("segment 1 state=%q ended=%t after cascade, want still open", state, ended)
	}

	page := api.events("main")
	if len(page.Events) != 5 {
		t.Fatalf("events after missing branch cascade = %d, want 5 (3 accepted and 2 voided)", len(page.Events))
	}
	voided := branchInvariantsEventsByType(page.Events, "segment_voided")
	if len(voided) != 2 {
		t.Fatalf("segment_voided events = %d, want 2", len(voided))
	}
	wantIDs := []int64{2, 3}
	wantReasons := []string{"branch_changed", "superseded"}
	for i, event := range voided {
		id := wantIDs[i]
		if event.SegmentID != id {
			t.Fatalf("voided event %d segment_id = %d, want %d", i, event.SegmentID, id)
		}
		if event.Target != "main" {
			t.Fatalf("voided event segment %d target = %q, want main", id, event.Target)
		}
		if event.Reason != wantReasons[i] {
			t.Fatalf("segment %d void reason = %q, want %q", id, event.Reason, wantReasons[i])
		}
		if event.NextBase != heads[0] {
			t.Fatalf("segment %d void next_base = %q, want common next_base %q", id, event.NextBase, heads[0])
		}
		if event.By != "system" {
			t.Fatalf("segment %d void by = %q, want system", id, event.By)
		}
		if event.ReasonDetail != "" {
			t.Fatalf("segment %d automatic void reason_detail = %q, want empty", id, event.ReasonDetail)
		}
		if event.Branch != branches[i+1] {
			t.Fatalf("segment %d void branch = %q, want %q", id, event.Branch, branches[i+1])
		}
		if event.Head != heads[i+1] {
			t.Fatalf("segment %d void head = %q, want %q", id, event.Head, heads[i+1])
		}
		if state, ended := branchInvariantsSegmentEnded(t, f, id); state != "voided" || !ended {
			t.Fatalf("segment %d row state=%q ended=%t, want voided and ended", id, state, ended)
		}
	}
}

func branchInvariantsNormalIdempotent(t *testing.T) {
	f, git, base := branchInvariantsStart(t,
		withTrainConfig(func(c *train.Config) {
			c.SelfHostedLabels = []string{"linux"}
		}),
	)
	api := &branchInvariantsAPI{t: t, f: f}
	firstBranch := "train/main/inv-normal-idem-1"
	firstHead := git.commitFrom(firstBranch, base, "normal idempotent one")
	firstRequest := branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      firstBranch,
		Head:        firstHead,
		Base:        base,
		Tag:         "idem-one",
		RequestedBy: "alice",
	}
	firstResponse := api.requireSubmit(firstRequest)
	if firstResponse.SegmentID != 1 || firstResponse.State != "accepted" || firstResponse.Position != 1 ||
		firstResponse.VoidedSegments == nil || len(firstResponse.VoidedSegments) != 0 {
		t.Fatalf("first submit response = %+v, want accepted segment 1 at position 1 with empty voided_segments", firstResponse)
	}

	secondBranch := "train/main/inv-normal-idem-2"
	secondHead := git.commitFrom(secondBranch, firstHead, "normal idempotent two")
	secondResponse := api.requireSubmit(branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      secondBranch,
		Head:        secondHead,
		Base:        firstHead,
		RequestedBy: "bob",
	})
	if secondResponse.SegmentID != 2 || secondResponse.State != "accepted" || secondResponse.Position != 2 {
		t.Fatalf("second submit response = %+v, want accepted segment 2 at position 2", secondResponse)
	}

	statusBefore := f.Status(branchInvariantsProject, "main")
	eventsBefore := api.events("main")
	replayStatus, replayBody := api.submit(firstRequest)
	if replayStatus != http.StatusOK {
		t.Fatalf("idempotent normal replay status = %d body=%s, want 200", replayStatus, replayBody)
	}
	replay := branchInvariantsDecode[train.SubmitResponse](t, replayBody)
	if replay.SegmentID != firstResponse.SegmentID || replay.State != "accepted" || replay.Position != 1 ||
		replay.Cursor != statusBefore.Cursor || replay.VoidedSegments == nil || len(replay.VoidedSegments) != 0 {
		t.Fatalf("idempotent response = %+v, want segment %d accepted position 1 cursor %d with empty voided_segments",
			replay, firstResponse.SegmentID, statusBefore.Cursor)
	}
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if got := len(branchInvariantsEventsByType(eventsBefore.Events, "segment_accepted")); got != 2 {
		t.Fatalf("segment_accepted events = %d, want 2", got)
	}
	if state := branchInvariantsSegmentState(t, f, 2); state != "accepted" {
		t.Fatalf("later segment 2 state = %q, want accepted", state)
	}
}

func branchInvariantsUrgentIdempotent(t *testing.T) {
	f, git, base := branchInvariantsStart(t,
		withTrainConfig(func(c *train.Config) {
			c.SelfHostedLabels = []string{"linux"}
		}),
	)
	api := &branchInvariantsAPI{t: t, f: f}
	firstBranch := "train/main/inv-urgent-idem-1"
	firstHead := git.commitFrom(firstBranch, base, "urgent idempotent first")
	firstResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: firstBranch, Head: firstHead, Base: base, RequestedBy: "alice",
	})
	if firstResp.SegmentID != 1 || firstResp.Position != 1 {
		t.Fatalf("first submit response = %+v, want segment 1 position 1", firstResp)
	}
	secondBranch := "train/main/inv-urgent-idem-2"
	secondHead := git.commitFrom(secondBranch, firstHead, "urgent idempotent second")
	secondResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: secondBranch, Head: secondHead, Base: firstHead, RequestedBy: "bob",
	})
	if secondResp.SegmentID != 2 || secondResp.Position != 2 {
		t.Fatalf("second submit response = %+v, want segment 2 position 2", secondResp)
	}
	thirdBranch := "train/main/inv-urgent-idem-3"
	thirdHead := git.commitFrom(thirdBranch, secondHead, "urgent idempotent third")
	thirdResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: thirdBranch, Head: thirdHead, Base: secondHead, RequestedBy: "carol",
	})
	if thirdResp.SegmentID != 3 || thirdResp.Position != 3 {
		t.Fatalf("third submit response = %+v, want segment 3 position 3", thirdResp)
	}

	urgentBranch := "train/main/inv-urgent-idem-urgent"
	urgentHead := git.commitFrom(urgentBranch, firstHead, "urgent fix")
	urgentRequest := branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      urgentBranch,
		Head:        urgentHead,
		Base:        firstHead,
		Tag:         "hotfix-1",
		RequestedBy: "alice",
		Mode:        "urgent",
		Reason:      "security fix must land first",
	}
	urgentResponse := api.requireSubmit(urgentRequest)
	if urgentResponse.SegmentID != 4 || urgentResponse.State != "accepted" || urgentResponse.Position != 2 ||
		!reflect.DeepEqual(urgentResponse.VoidedSegments, []int64{2, 3}) {
		t.Fatalf("urgent insert response = %+v, want accepted segment 4 at position 2 voiding [2 3]", urgentResponse)
	}

	eventsAfterUrgent := api.events("main")
	for _, id := range []int64{2, 3} {
		event := branchInvariantsEventForSegment(t, eventsAfterUrgent.Events, "segment_voided", id)
		if event.Target != "main" {
			t.Fatalf("segment %d void event target = %q, want main", id, event.Target)
		}
		if event.Reason != "urgent_insert" {
			t.Fatalf("segment %d void reason = %q, want urgent_insert", id, event.Reason)
		}
		if event.ReasonDetail != urgentRequest.Reason {
			t.Fatalf("segment %d void reason_detail = %q, want %q", id, event.ReasonDetail, urgentRequest.Reason)
		}
		if event.By != "alice" {
			t.Fatalf("segment %d void by = %q, want alice", id, event.By)
		}
		if event.NextBase != urgentHead {
			t.Fatalf("segment %d void next_base = %q, want %q", id, event.NextBase, urgentHead)
		}
		if state, ended := branchInvariantsSegmentEnded(t, f, id); state != "voided" || !ended {
			t.Fatalf("segment %d row state=%q ended=%t, want voided and ended", id, state, ended)
		}
	}
	acceptedEvent := branchInvariantsEventForSegment(t, eventsAfterUrgent.Events, "segment_accepted", 4)
	if acceptedEvent.Kind != "urgent" {
		t.Fatalf("urgent accepted kind = %q, want urgent", acceptedEvent.Kind)
	}
	if acceptedEvent.Reason != urgentRequest.Reason {
		t.Fatalf("urgent accepted reason = %q, want %q", acceptedEvent.Reason, urgentRequest.Reason)
	}
	if acceptedEvent.RequestedBy != "alice" {
		t.Fatalf("urgent accepted requested_by = %q, want alice", acceptedEvent.RequestedBy)
	}
	if !reflect.DeepEqual(acceptedEvent.VoidedSegments, []int64{2, 3}) {
		t.Fatalf("urgent accepted voided_segments = %v, want [2 3]", acceptedEvent.VoidedSegments)
	}

	laterBranch := "train/main/inv-urgent-idem-later"
	laterHead := git.commitFrom(laterBranch, urgentHead, "later work after urgent")
	laterResponse := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: laterBranch, Head: laterHead, Base: urgentHead, Tag: "later", RequestedBy: "bob",
	})
	if laterResponse.SegmentID != 5 || laterResponse.State != "accepted" || laterResponse.Position != 3 {
		t.Fatalf("later submit response = %+v, want accepted segment 5 at position 3", laterResponse)
	}

	statusBefore := f.Status(branchInvariantsProject, "main")
	if ids := branchInvariantsSegmentIDs(statusBefore); !reflect.DeepEqual(ids, []int64{1, 4, 5}) {
		t.Fatalf("open segment ids = %v, want [1 4 5]", ids)
	}
	eventsBefore := api.events("main")
	if len(eventsBefore.Events) != 7 {
		t.Fatalf("events after urgent insert and later submit = %d, want 7", len(eventsBefore.Events))
	}

	replayStatus, replayBody := api.submit(urgentRequest)
	if replayStatus != http.StatusOK {
		t.Fatalf("idempotent urgent replay status = %d body=%s, want 200", replayStatus, replayBody)
	}
	replay := branchInvariantsDecode[train.SubmitResponse](t, replayBody)
	if replay.SegmentID != urgentResponse.SegmentID || replay.State != "accepted" || replay.Position != 2 ||
		replay.Cursor != statusBefore.Cursor || replay.VoidedSegments == nil || len(replay.VoidedSegments) != 0 {
		t.Fatalf("urgent replay response = %+v, want segment %d accepted position 2 cursor %d with empty voided_segments",
			replay, urgentResponse.SegmentID, statusBefore.Cursor)
	}
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if state := branchInvariantsSegmentState(t, f, 5); state != "accepted" {
		t.Fatalf("later segment 5 state = %q, want accepted after urgent replay", state)
	}
}

func branchInvariantsCrossModeConflict(t *testing.T) {
	f, git, base := branchInvariantsStart(t,
		withTrainConfig(func(c *train.Config) {
			c.SelfHostedLabels = []string{"linux"}
		}),
	)
	api := &branchInvariantsAPI{t: t, f: f}
	normalBranch := "train/main/inv-mode-normal"
	normalHead := git.commitFrom(normalBranch, base, "normal segment")
	normalResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: normalBranch, Head: normalHead, Base: base, RequestedBy: "alice",
	})
	if normalResp.SegmentID != 1 || normalResp.State != "accepted" || normalResp.Position != 1 {
		t.Fatalf("normal submit response = %+v, want segment 1 accepted position 1", normalResp)
	}

	statusBefore := f.Status(branchInvariantsProject, "main")
	eventsBefore := api.events("main")
	submitRes := api.submitResponse(branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      normalBranch,
		Head:        normalHead,
		Base:        base,
		Mode:        "urgent",
		Reason:      "switch mode for an open normal segment",
		RequestedBy: "alice",
	})
	problem := branchInvariantsRequireProblem(t, submitRes, apperr.Conflict)
	problem.requireInt(t, "branch_in_flight", normalResp.SegmentID)
	problem.requireString(t, "next_base", normalHead)
	problem.requireStrings(t, "insert_points", []string{base, normalHead})
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if state := branchInvariantsSegmentState(t, f, 1); state != "accepted" {
		t.Fatalf("segment 1 state after mode conflict = %q, want accepted", state)
	}

	urgentBranch := "train/main/inv-mode-urgent"
	urgentHead := git.commitFrom(urgentBranch, normalHead, "urgent tail segment")
	urgentResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      urgentBranch,
		Head:        urgentHead,
		Base:        normalHead,
		Mode:        "urgent",
		Reason:      "urgent at queue tail",
		RequestedBy: "alice",
	})
	if urgentResp.SegmentID != 2 || urgentResp.State != "accepted" || urgentResp.Position != 2 ||
		urgentResp.VoidedSegments == nil || len(urgentResp.VoidedSegments) != 0 {
		t.Fatalf("urgent tail response = %+v, want accepted segment 2 at position 2 with empty voided_segments", urgentResp)
	}

	statusBefore = f.Status(branchInvariantsProject, "main")
	eventsBefore = api.events("main")
	submitRes = api.submitResponse(branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      urgentBranch,
		Head:        urgentHead,
		Base:        urgentHead,
		RequestedBy: "bob",
	})
	problem = branchInvariantsRequireProblem(t, submitRes, apperr.Conflict)
	problem.requireInt(t, "branch_in_flight", urgentResp.SegmentID)
	problem.requireAbsent(t, "next_base", "insert_points")
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if state := branchInvariantsSegmentState(t, f, 2); state != "accepted" {
		t.Fatalf("segment 2 state after reverse mode conflict = %q, want accepted", state)
	}
}

func branchInvariantsOtherTargetNoShortcut(t *testing.T) {
	f, git, base := branchInvariantsStart(t,
		withTrainConfig(func(c *train.Config) {
			c.AllowedTargets = []string{"main", "release"}
			c.SelfHostedLabels = []string{"linux"}
		}),
	)
	api := &branchInvariantsAPI{t: t, f: f}
	git.createBranch("release", base)
	releaseStatus := f.Status(branchInvariantsProject, "release")
	if releaseStatus.TargetHead != base || releaseStatus.NextBase != base || releaseStatus.Cursor != 0 {
		t.Fatalf("initial release status = %+v, want target_head and next_base %s with cursor 0", releaseStatus, base)
	}
	releaseAPI := &branchInvariantsAPI{t: t, f: f, target: "release"}

	mainBranch := "train/main/inv-other-target"
	mainHead := git.commitFrom(mainBranch, base, "main target branch")
	firstResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: mainBranch, Head: mainHead, Base: base, RequestedBy: "alice",
	})
	if firstResp.SegmentID != 1 || firstResp.State != "accepted" || firstResp.Position != 1 {
		t.Fatalf("main submit response = %+v, want segment 1 accepted position 1", firstResp)
	}

	mainStatusBefore := f.Status(branchInvariantsProject, "main")
	mainEventsBefore := api.events("main")
	releaseStatusBefore := f.Status(branchInvariantsProject, "release")
	releaseEventsBefore := releaseAPI.events("release")

	submitRes := api.submitResponse(branchInvariantsSubmitRequest{
		Target:      "release",
		Branch:      mainBranch,
		Head:        mainHead,
		Base:        base,
		RequestedBy: "alice",
	})
	problem := branchInvariantsRequireProblem(t, submitRes, apperr.InvalidArgument)
	if !strings.Contains(strings.ToLower(problem.Title+" "+problem.Detail), "branch") {
		t.Fatalf("other target problem = title %q detail %q, want branch prefix detail", problem.Title, problem.Detail)
	}
	problem.requireInt(t, "branch_in_flight", firstResp.SegmentID)
	branchInvariantsRequireStatusUnchanged(t, mainStatusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, mainEventsBefore, api.events("main"))
	branchInvariantsRequireStatusUnchanged(t, releaseStatusBefore, f.Status(branchInvariantsProject, "release"))
	branchInvariantsRequireEventsUnchanged(t, releaseEventsBefore, releaseAPI.events("release"))
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_events WHERE target = ?", "release"); got != 0 {
		t.Fatalf("release events after refused same branch submit = %d, want 0", got)
	}

	releaseBranch := "train/release/inv-other-target"
	releaseHead := git.commitFrom(releaseBranch, base, "release target branch")
	releaseResp := releaseAPI.requireSubmit(branchInvariantsSubmitRequest{
		Target: "release", Branch: releaseBranch, Head: releaseHead, Base: base, RequestedBy: "bob",
	})
	if releaseResp.SegmentID != 2 || releaseResp.State != "accepted" || releaseResp.Position != 1 ||
		releaseResp.VoidedSegments == nil || len(releaseResp.VoidedSegments) != 0 {
		t.Fatalf("release submit response = %+v, want accepted segment 2 at position 1 with empty voided_segments", releaseResp)
	}
	releaseAfter := f.Status(branchInvariantsProject, "release")
	if ids := branchInvariantsSegmentIDs(releaseAfter); !reflect.DeepEqual(ids, []int64{releaseResp.SegmentID}) {
		t.Fatalf("release open segments = %v, want [%d]", ids, releaseResp.SegmentID)
	}
	if releaseAfter.NextBase != releaseHead {
		t.Fatalf("release next_base = %q, want %q", releaseAfter.NextBase, releaseHead)
	}
	branchInvariantsRequireStatusUnchanged(t, mainStatusBefore, f.Status(branchInvariantsProject, "main"))
	if got := branchInvariantsSegmentState(t, f, 1); got != "accepted" {
		t.Fatalf("main segment 1 state = %q, want accepted", got)
	}
}

func branchInvariantsSameBranchNewHead(t *testing.T) {
	f, git, base := branchInvariantsStart(t,
		withTrainConfig(func(c *train.Config) {
			c.SelfHostedLabels = []string{"linux"}
		}),
	)
	api := &branchInvariantsAPI{t: t, f: f}
	branch := "train/main/inv-same-branch"
	firstHead := git.commitFrom(branch, base, "same branch version one")
	firstResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: branch, Head: firstHead, Base: base, RequestedBy: "alice",
	})
	if firstResp.SegmentID != 1 || firstResp.State != "accepted" || firstResp.Position != 1 {
		t.Fatalf("first submit response = %+v, want segment 1 accepted position 1", firstResp)
	}

	secondHead := git.commitFrom(branch, firstHead, "same branch version two")
	if secondHead == firstHead {
		t.Fatalf("advanced branch head %q equals previous head", secondHead)
	}
	statusBefore := f.Status(branchInvariantsProject, "main")
	eventsBefore := api.events("main")
	submitRes := api.submitResponse(branchInvariantsSubmitRequest{
		Target: "main", Branch: branch, Head: secondHead, Base: firstHead, RequestedBy: "alice",
	})
	problem := branchInvariantsRequireProblem(t, submitRes, apperr.Conflict)
	problem.requireInt(t, "branch_in_flight", firstResp.SegmentID)
	problem.requireAbsent(t, "next_base", "actual_head")
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if state := branchInvariantsSegmentState(t, f, 1); state != "accepted" {
		t.Fatalf("segment 1 state after same branch conflict = %q, want accepted", state)
	}

	cancelResp := api.requireCancel(firstResp.SegmentID, "rebuild against new next_base", "alice")
	if cancelResp.NextBase != base || !reflect.DeepEqual(cancelResp.VoidedSegments, []int64{firstResp.SegmentID}) {
		t.Fatalf("cancel response = %+v, want next_base %s voiding [%d]", cancelResp, base, firstResp.SegmentID)
	}
	resubmitResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: branch, Head: secondHead, Base: base, RequestedBy: "alice",
	})
	if resubmitResp.SegmentID != 2 || resubmitResp.State != "accepted" || resubmitResp.Position != 1 ||
		resubmitResp.VoidedSegments == nil || len(resubmitResp.VoidedSegments) != 0 {
		t.Fatalf("resubmit response = %+v, want accepted segment 2 position 1 with empty voided_segments", resubmitResp)
	}
	if state := branchInvariantsSegmentState(t, f, 1); state != "voided" {
		t.Fatalf("old segment 1 state = %q, want voided", state)
	}
	if state := branchInvariantsSegmentState(t, f, 2); state != "accepted" {
		t.Fatalf("new segment 2 state = %q, want accepted", state)
	}
}

func branchInvariantsLinearRejections(t *testing.T) {
	f, git, base := branchInvariantsStart(t,
		withTrainConfig(func(c *train.Config) {
			c.SelfHostedLabels = []string{"linux"}
		}),
	)
	api := &branchInvariantsAPI{t: t, f: f}
	firstBranch := "train/main/inv-linear-first"
	firstHead := git.commitFrom(firstBranch, base, "linear first")
	firstResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: firstBranch, Head: firstHead, Base: base, RequestedBy: "alice",
	})
	if firstResp.SegmentID != 1 || firstResp.State != "accepted" || firstResp.Position != 1 {
		t.Fatalf("first submit response = %+v, want segment 1 accepted position 1", firstResp)
	}

	siblingBranch := "train/main/inv-linear-sibling"
	siblingHead := git.commitFrom(siblingBranch, base, "linear sibling")
	statusBefore := f.Status(branchInvariantsProject, "main")
	eventsBefore := api.events("main")
	submitRes := api.submitResponse(branchInvariantsSubmitRequest{
		Target: "main", Branch: siblingBranch, Head: siblingHead, Base: firstHead, RequestedBy: "alice",
	})
	problem := branchInvariantsRequireProblem(t, submitRes, apperr.Conflict)
	if !strings.Contains(strings.ToLower(problem.Title+" "+problem.Detail), "ancestor") {
		t.Fatalf("non-descendant conflict problem = title %q detail %q, want ancestor detail", problem.Title, problem.Detail)
	}
	problem.requireAbsent(t, "next_base", "insert_points", "actual_head", "branch_in_flight", "capacity", "current_target_head")
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if got := branchInvariantsSegmentState(t, f, 1); got != "accepted" {
		t.Fatalf("segment 1 state after non-descendant rejection = %q, want accepted", got)
	}

	mergeInto := "train/main/inv-linear-merge"
	mergeFrom := "train/main/inv-linear-side"
	mergeHead := git.mergeBranch(mergeInto, mergeFrom, firstHead)
	submitRes = api.submitResponse(branchInvariantsSubmitRequest{
		Target: "main", Branch: mergeInto, Head: mergeHead, Base: firstHead, RequestedBy: "alice",
	})
	problem = branchInvariantsRequireProblem(t, submitRes, apperr.Conflict)
	if !strings.Contains(strings.ToLower(problem.Title+" "+problem.Detail), "merge") {
		t.Fatalf("merge commit conflict problem = title %q detail %q, want merge commit detail", problem.Title, problem.Detail)
	}
	problem.requireAbsent(t, "next_base", "insert_points", "actual_head", "branch_in_flight", "capacity", "current_target_head")
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_segments"); got != 1 {
		t.Fatalf("segments count after linear rejections = %d, want 1", got)
	}
}

func branchInvariantsUrgentCapacity(t *testing.T) {
	f, git, base := branchInvariantsStart(t,
		withTrainConfig(func(c *train.Config) {
			c.TrainCapacity = 2
			c.SelfHostedLabels = []string{"linux"}
		}),
	)
	api := &branchInvariantsAPI{t: t, f: f}
	firstBranch := "train/main/inv-cap-1"
	firstHead := git.commitFrom(firstBranch, base, "capacity first")
	firstResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: firstBranch, Head: firstHead, Base: base, RequestedBy: "alice",
	})
	if firstResp.SegmentID != 1 || firstResp.State != "accepted" || firstResp.Position != 1 {
		t.Fatalf("first submit response = %+v, want segment 1 accepted position 1", firstResp)
	}

	tailBranch := "train/main/inv-cap-tail"
	tailHead := git.commitFrom(tailBranch, firstHead, "urgent at tail")
	tailRequest := branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      tailBranch,
		Head:        tailHead,
		Base:        firstHead,
		Mode:        "urgent",
		Reason:      "tail urgent",
		RequestedBy: "alice",
	}
	tailResp := api.requireSubmit(tailRequest)
	if tailResp.SegmentID != 2 || tailResp.State != "accepted" || tailResp.Position != 2 ||
		tailResp.VoidedSegments == nil || len(tailResp.VoidedSegments) != 0 {
		t.Fatalf("urgent tail response = %+v, want accepted segment 2 position 2 with empty voided_segments", tailResp)
	}
	statusTail := f.Status(branchInvariantsProject, "main")
	if ids := branchInvariantsSegmentIDs(statusTail); !reflect.DeepEqual(ids, []int64{1, 2}) {
		t.Fatalf("open segment ids after urgent tail = %v, want [1 2]", ids)
	}
	if statusTail.NextBase != tailHead {
		t.Fatalf("next_base after urgent tail = %q, want %q", statusTail.NextBase, tailHead)
	}
	if seg := branchInvariantsFindSegment(t, statusTail, 2); seg.Kind != "urgent" || seg.State != "accepted" {
		t.Fatalf("urgent tail segment = %+v, want urgent accepted", seg)
	}
	tailAccepted := branchInvariantsEventForSegment(t, api.events("main").Events, "segment_accepted", 2)
	if tailAccepted.Kind != "urgent" {
		t.Fatalf("urgent tail accepted kind = %q, want urgent", tailAccepted.Kind)
	}
	if tailAccepted.Reason != tailRequest.Reason {
		t.Fatalf("urgent tail accepted reason = %q, want %q", tailAccepted.Reason, tailRequest.Reason)
	}
	if len(tailAccepted.VoidedSegments) != 0 {
		t.Fatalf("urgent tail accepted voided_segments = %v, want empty", tailAccepted.VoidedSegments)
	}

	overflowBranch := "train/main/inv-cap-overflow"
	overflowHead := git.commitFrom(overflowBranch, tailHead, "urgent overflow")
	statusBefore := f.Status(branchInvariantsProject, "main")
	eventsBefore := api.events("main")
	submitRes := api.submitResponse(branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      overflowBranch,
		Head:        overflowHead,
		Base:        tailHead,
		Mode:        "urgent",
		Reason:      "overflow at capacity",
		RequestedBy: "alice",
	})
	problem := branchInvariantsRequireProblem(t, submitRes, apperr.Conflict)
	problem.requireInt(t, "capacity", 2)
	problem.requireString(t, "next_base", tailHead)
	problem.requireStrings(t, "insert_points", []string{base, firstHead, tailHead})
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_segments WHERE state NOT IN ('landed', 'voided')"); got != 2 {
		t.Fatalf("open segment count after capacity conflict = %d, want 2", got)
	}

	middleBranch := "train/main/inv-cap-middle"
	middleHead := git.commitFrom(middleBranch, firstHead, "insert after first")
	middleRequest := branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      middleBranch,
		Head:        middleHead,
		Base:        firstHead,
		Mode:        "urgent",
		Reason:      "free capacity by voiding the tail",
		RequestedBy: "alice",
	}
	middleResp := api.requireSubmit(middleRequest)
	if middleResp.SegmentID != 3 || middleResp.State != "accepted" || middleResp.Position != 2 ||
		!reflect.DeepEqual(middleResp.VoidedSegments, []int64{2}) {
		t.Fatalf("urgent middle response = %+v, want accepted segment 3 position 2 voiding [2]", middleResp)
	}
	statusAfter := f.Status(branchInvariantsProject, "main")
	if ids := branchInvariantsSegmentIDs(statusAfter); !reflect.DeepEqual(ids, []int64{1, 3}) {
		t.Fatalf("open segment ids after urgent middle = %v, want [1 3]", ids)
	}
	if statusAfter.NextBase != middleHead {
		t.Fatalf("next_base after urgent middle = %q, want %q", statusAfter.NextBase, middleHead)
	}
	if seg := branchInvariantsFindSegment(t, statusAfter, 3); seg.Kind != "urgent" {
		t.Fatalf("middle segment kind = %q, want urgent", seg.Kind)
	}
	eventsAfter := api.events("main")
	if len(eventsAfter.Events) != 4 {
		t.Fatalf("events after urgent middle = %d, want 4", len(eventsAfter.Events))
	}
	voidedTail := branchInvariantsEventForSegment(t, eventsAfter.Events, "segment_voided", 2)
	if voidedTail.Reason != "urgent_insert" {
		t.Fatalf("voided tail reason = %q, want urgent_insert", voidedTail.Reason)
	}
	if voidedTail.ReasonDetail != middleRequest.Reason {
		t.Fatalf("voided tail reason_detail = %q, want %q", voidedTail.ReasonDetail, middleRequest.Reason)
	}
	if voidedTail.By != "alice" {
		t.Fatalf("voided tail by = %q, want alice", voidedTail.By)
	}
	if voidedTail.NextBase != middleHead {
		t.Fatalf("voided tail next_base = %q, want %q", voidedTail.NextBase, middleHead)
	}
	acceptedMiddle := branchInvariantsEventForSegment(t, eventsAfter.Events, "segment_accepted", 3)
	if acceptedMiddle.Kind != "urgent" {
		t.Fatalf("middle accepted kind = %q, want urgent", acceptedMiddle.Kind)
	}
	if acceptedMiddle.Reason != middleRequest.Reason {
		t.Fatalf("middle accepted reason = %q, want %q", acceptedMiddle.Reason, middleRequest.Reason)
	}
	if acceptedMiddle.Base != firstHead {
		t.Fatalf("middle accepted base = %q, want %q", acceptedMiddle.Base, firstHead)
	}
	if acceptedMiddle.Head != middleHead {
		t.Fatalf("middle accepted head = %q, want %q", acceptedMiddle.Head, middleHead)
	}
	if !reflect.DeepEqual(acceptedMiddle.VoidedSegments, []int64{2}) {
		t.Fatalf("middle accepted voided_segments = %v, want [2]", acceptedMiddle.VoidedSegments)
	}
	if state := branchInvariantsSegmentState(t, f, 1); state != "accepted" {
		t.Fatalf("segment 1 state = %q, want accepted", state)
	}
	if state, ended := branchInvariantsSegmentEnded(t, f, 2); state != "voided" || !ended {
		t.Fatalf("segment 2 state=%q ended=%t, want voided and ended", state, ended)
	}
	if state := branchInvariantsSegmentState(t, f, 3); state != "accepted" {
		t.Fatalf("segment 3 state = %q, want accepted", state)
	}
}

func branchInvariantsNormalCapacity(t *testing.T) {
	f, git, base := branchInvariantsStart(t,
		withTrainConfig(func(c *train.Config) {
			c.TrainCapacity = 2
			c.SelfHostedLabels = []string{"linux"}
		}),
	)
	api := &branchInvariantsAPI{t: t, f: f}
	branches := []string{
		"train/main/inv-normal-cap-1",
		"train/main/inv-normal-cap-2",
	}
	heads := make([]string, 0, len(branches))
	previous := base
	for i, branch := range branches {
		head := git.commitFrom(branch, previous, fmt.Sprintf("normal capacity segment %d", i+1))
		resp := api.requireSubmit(branchInvariantsSubmitRequest{
			Target:      "main",
			Branch:      branch,
			Head:        head,
			Base:        previous,
			Tag:         fmt.Sprintf("normal-cap-%d", i+1),
			RequestedBy: "alice",
		})
		if resp.SegmentID != int64(i+1) || resp.State != "accepted" || resp.Position != i+1 ||
			resp.VoidedSegments == nil || len(resp.VoidedSegments) != 0 {
			t.Fatalf("normal submit %d response = %+v, want accepted segment %d position %d", i+1, resp, i+1, i+1)
		}
		heads = append(heads, head)
		previous = head
	}

	overflowBranch := "train/main/inv-normal-cap-3"
	overflowHead := git.commitFrom(overflowBranch, heads[1], "normal over capacity")
	statusBefore := f.Status(branchInvariantsProject, "main")
	eventsBefore := api.events("main")
	submitRes := api.submitResponse(branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      overflowBranch,
		Head:        overflowHead,
		Base:        heads[1],
		Tag:         "normal-overflow",
		RequestedBy: "alice",
	})
	problem := branchInvariantsRequireProblem(t, submitRes, apperr.Conflict)
	if problem.Title != "train capacity reached" || problem.Detail != "open segments have reached train_capacity" {
		t.Fatalf("normal capacity problem = title %q detail %q, want train capacity reached", problem.Title, problem.Detail)
	}
	problem.requireInt(t, "capacity", 2)
	problem.requireAbsent(t, "next_base", "insert_points", "actual_head", "branch_in_flight", "current_target_head")
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_segments WHERE state NOT IN ('landed', 'voided')"); got != 2 {
		t.Fatalf("open segment count after normal capacity conflict = %d, want 2", got)
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_segments WHERE branch = ?", overflowBranch); got != 0 {
		t.Fatalf("segments for rejected branch %s = %d, want 0", overflowBranch, got)
	}

	cancelResp := api.requireCancel(1, "free train capacity", "alice")
	if cancelResp.NextBase != base || !reflect.DeepEqual(cancelResp.VoidedSegments, []int64{1, 2}) {
		t.Fatalf("cancel response = %+v, want next_base %s voiding [1 2]", cancelResp, base)
	}
	for _, id := range []int64{1, 2} {
		if state, ended := branchInvariantsSegmentEnded(t, f, id); state != "voided" || !ended {
			t.Fatalf("segment %d after cancel state=%q ended=%t, want voided and ended", id, state, ended)
		}
	}

	afterBranch := "train/main/inv-normal-cap-after"
	afterHead := git.commitFrom(afterBranch, base, "accepted after cancel")
	afterResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      afterBranch,
		Head:        afterHead,
		Base:        base,
		Tag:         "normal-after-cancel",
		RequestedBy: "alice",
	})
	if afterResp.SegmentID != 3 || afterResp.State != "accepted" || afterResp.Position != 1 ||
		afterResp.VoidedSegments == nil || len(afterResp.VoidedSegments) != 0 {
		t.Fatalf("submit after cancel response = %+v, want accepted segment 3 position 1", afterResp)
	}
	statusAfter := f.Status(branchInvariantsProject, "main")
	if ids := branchInvariantsSegmentIDs(statusAfter); !reflect.DeepEqual(ids, []int64{3}) {
		t.Fatalf("open segment ids after capacity released = %v, want [3]", ids)
	}
	if statusAfter.NextBase != afterHead {
		t.Fatalf("next_base after capacity released = %q, want %q", statusAfter.NextBase, afterHead)
	}
}

func branchInvariantsBranchChangeCleanup(t *testing.T) {
	f, git, base := branchInvariantsStart(t)
	api := &branchInvariantsAPI{t: t, f: f}
	f.GitHub().SetProtection(branchInvariantsProject, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetChecks(branchInvariantsProject, base, fakegithub.CheckRun{
		ID: 6100, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 6101, HeadSHA: base,
	})
	branches := []string{
		"train/main/inv-cleanup-1",
		"train/main/inv-cleanup-2",
		"train/main/inv-cleanup-3",
	}
	heads := make([]string, 0, len(branches))
	previous := base
	for i, branch := range branches {
		head := git.commitFrom(branch, previous, fmt.Sprintf("cleanup segment %d", i+1))
		resp := api.requireSubmit(branchInvariantsSubmitRequest{
			Target:      "main",
			Branch:      branch,
			Head:        head,
			Base:        previous,
			Tag:         fmt.Sprintf("cleanup-%d", i+1),
			RequestedBy: "alice",
		})
		if resp.SegmentID != int64(i+1) || resp.State != "accepted" || resp.Position != i+1 {
			t.Fatalf("submit %d response = %+v, want accepted segment %d position %d", i+1, resp, i+1, i+1)
		}
		heads = append(heads, head)
		previous = head
	}
	branchInvariantsSync(t, f, "main")

	status := f.Status(branchInvariantsProject, "main")
	prBySegment := make(map[int64]int, len(branches))
	runs := make([]fakegithub.WorkflowRun, 0, len(branches))
	for i := range branches {
		id := int64(i + 1)
		segment := branchInvariantsFindSegment(t, status, id)
		if segment.State != "checking" || segment.CheckPR == nil || *segment.CheckPR <= 0 {
			t.Fatalf("segment %d before cleanup = %+v, want checking with check_pr", id, segment)
		}
		prBySegment[id] = *segment.CheckPR
		suiteID := int64(6200 + i)
		runID := int64(6300 + i)
		f.GitHub().SetChecks(branchInvariantsProject, heads[i], fakegithub.CheckRun{
			ID: int64(6400 + i), Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: suiteID, HeadSHA: heads[i],
		})
		runs = append(runs, fakegithub.WorkflowRun{
			ID: runID, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: heads[i],
			CheckSuiteID: suiteID, RunAttempt: 1, URL: fmt.Sprintf("https://example.test/runs/%d", runID),
			PullRequests: []int{prBySegment[id]},
		})
		f.GitHub().SetJobs(branchInvariantsProject, runID, fakegithub.Job{ID: int64(6500 + i), RunID: runID, Name: "unit", Status: "in_progress"})
	}
	f.GitHub().SetWorkflowRuns(branchInvariantsProject, runs...)
	branchInvariantsSync(t, f, "main")
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_runs WHERE ended IS NULL"); got != int64(len(branches)) {
		t.Fatalf("unfinished runs before branch change = %d, want %d", got, len(branches))
	}

	git.forcePush(branches[0], base, "rewritten cleanup segment")
	branchInvariantsSync(t, f, "main")

	for i := range branches {
		if state, ended := branchInvariantsSegmentEnded(t, f, int64(i+1)); state != "voided" || !ended {
			t.Fatalf("segment %d after branch change state=%q ended=%t, want voided and ended", i+1, state, ended)
		}
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_actions WHERE status = 'pending'"); got != 0 {
		t.Fatalf("pending actions after branch change cleanup = %d, want 0", got)
	}
	for _, kind := range []string{"close_check_request", "cancel_run"} {
		if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_actions WHERE kind = ? AND target = 'main' AND status = 'done'", kind); got != int64(len(branches)) {
			t.Fatalf("done %s actions after branch change cleanup = %d, want %d", kind, got, len(branches))
		}
	}
	pulls := branchInvariantsFakePulls(f)
	for i := range branches {
		id := int64(i + 1)
		pr := prBySegment[id]
		if pulls[pr].State != "closed" || !branchInvariantsPullCloseRequested(f, pr) {
			t.Fatalf("check request %d for segment %d was not closed: pulls=%v", pr, id, pulls)
		}
		runID := int64(6300 + i)
		if count := branchInvariantsRequestCount(f, http.MethodPost, fmt.Sprintf("/repos/%s/actions/runs/%d/cancel", branchInvariantsProject, runID)); count != 1 {
			t.Fatalf("cancel requests for segment %d run %d = %d, want 1", id, runID, count)
		}
		if info := branchInvariantsFakeRun(t, f, runID); info.Status != "completed" || info.Conclusion != "cancelled" {
			t.Fatalf("fake run %d for segment %d after cleanup = %+v, want completed cancelled", runID, id, info)
		}
	}
}

func branchInvariantsCommitStatusRetry(t *testing.T) {
	f, git, base := branchInvariantsStart(t)
	api := &branchInvariantsAPI{t: t, f: f}
	f.GitHub().SetProtection(branchInvariantsProject, "main", fakegithub.RequiredCheck{Context: "ci/status", AppID: 0})
	branch := "train/main/inv-commit-status"
	head := git.commitFrom(branch, base, "commit status segment")
	resp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "alice",
	})
	if resp.SegmentID != 1 || resp.State != "accepted" || resp.Position != 1 {
		t.Fatalf("submit response = %+v, want segment 1 accepted position 1", resp)
	}
	branchInvariantsSync(t, f, "main")
	segment := branchInvariantsFindSegment(t, f.Status(branchInvariantsProject, "main"), resp.SegmentID)
	if segment.State != "checking" {
		t.Fatalf("segment state before commit status failure = %q, want checking", segment.State)
	}

	f.GitHub().SetCommitStatuses(branchInvariantsProject, head, fakegithub.Status{
		Context:     "ci/status",
		State:       "failure",
		Description: "unit failed",
		TargetURL:   "https://ci.example.test/status/1",
	})
	branchInvariantsSync(t, f, "main")
	segment = branchInvariantsFindSegment(t, f.Status(branchInvariantsProject, "main"), resp.SegmentID)
	if segment.State != "failed" || segment.Failure == nil || len(segment.Failure.Checks) != 1 {
		t.Fatalf("segment after commit status failure = %+v, want failed with one check", segment)
	}
	check := segment.Failure.Checks[0]
	if check.Check != "ci/status" || check.Source != "commit_status" || check.AppID != 0 ||
		check.RunID != nil || check.Job != nil || check.Conclusion != nil ||
		check.State == nil || *check.State != "failure" {
		t.Fatalf("commit status failure check = %+v, want ci/status commit_status failure without run or job", check)
	}
	if check.TargetURL == nil || *check.TargetURL != "https://ci.example.test/status/1" {
		t.Fatalf("commit status target_url = %v, want https://ci.example.test/status/1", check.TargetURL)
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ?", resp.SegmentID); got != 0 {
		t.Fatalf("runs for commit status failure segment = %d, want 0", got)
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_failures WHERE segment_id = ? AND run_id IS NULL AND source = ?", resp.SegmentID, "commit_status"); got != 1 {
		t.Fatalf("commit status failure rows with null run_id = %d, want 1", got)
	}

	statusBefore := f.Status(branchInvariantsProject, "main")
	eventsBefore := api.events("main")
	retryRes := api.retryResponse(resp.SegmentID, "alice")
	problem := branchInvariantsRequireProblem(t, retryRes, apperr.InvalidState)
	if !strings.Contains(strings.ToLower(problem.Title+" "+problem.Detail), "workflow run") {
		t.Fatalf("commit status retry problem = title %q detail %q, want no workflow run detail", problem.Title, problem.Detail)
	}
	problem.requireNoExtensions(t)
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if state := branchInvariantsSegmentState(t, f, resp.SegmentID); state != "failed" {
		t.Fatalf("segment state after refused retry = %q, want failed", state)
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_actions WHERE kind = ?", "rerun_failed_jobs"); got != 0 {
		t.Fatalf("rerun_failed_jobs actions after refused retry = %d, want 0", got)
	}
	if got := len(branchInvariantsEventsByType(eventsBefore.Events, "segment_retry_requested")); got != 0 {
		t.Fatalf("segment_retry_requested events before failed cancel = %d, want 0", got)
	}

	cancelResp := api.requireCancel(resp.SegmentID, "cancel failed status segment", "alice")
	if cancelResp.NextBase != base || !reflect.DeepEqual(cancelResp.VoidedSegments, []int64{resp.SegmentID}) {
		t.Fatalf("cancel failed segment response = %+v, want next_base %s voiding [%d]", cancelResp, base, resp.SegmentID)
	}
	f.WaitTrainIdle()
	if state := branchInvariantsSegmentState(t, f, resp.SegmentID); state != "voided" {
		t.Fatalf("segment state after cancel = %q, want voided", state)
	}
	voidedEvent := branchInvariantsEventForSegment(t, api.events("main").Events, "segment_voided", resp.SegmentID)
	if voidedEvent.Reason != "cancelled" {
		t.Fatalf("failed segment cancel reason = %q, want cancelled", voidedEvent.Reason)
	}
	if voidedEvent.ReasonDetail != "cancel failed status segment" {
		t.Fatalf("failed segment cancel reason_detail = %q, want request reason", voidedEvent.ReasonDetail)
	}
	if voidedEvent.By != "alice" {
		t.Fatalf("failed segment cancel by = %q, want alice", voidedEvent.By)
	}
	if voidedEvent.NextBase != base {
		t.Fatalf("failed segment cancel next_base = %q, want %q", voidedEvent.NextBase, base)
	}
}

func branchInvariantsPausedUrgent(t *testing.T) {
	f, git, base := branchInvariantsStart(t)
	api := &branchInvariantsAPI{t: t, f: f}
	pauseResp := api.pause("main", "maintenance window", "ops")
	if pauseResp.State != "paused" || pauseResp.Reason != "maintenance window" {
		t.Fatalf("pause response = %+v, want paused with maintenance window", pauseResp)
	}
	statusBefore := f.Status(branchInvariantsProject, "main")
	if !statusBefore.Paused.Paused || !strings.Contains(statusBefore.Paused.Reason, "maintenance window") {
		t.Fatalf("paused status = %+v, want pause object with reason", statusBefore.Paused)
	}
	branch := "train/main/inv-paused"
	head := git.commitFrom(branch, base, "urgent while paused")
	eventsBefore := api.events("main")
	if len(eventsBefore.Events) != 1 || eventsBefore.Events[0].Type != "target_paused" {
		t.Fatalf("events after pause = %+v, want only target_paused", eventsBefore.Events)
	}

	submitRes := api.submitResponse(branchInvariantsSubmitRequest{
		Target:      "main",
		Branch:      branch,
		Head:        head,
		Base:        base,
		Mode:        "urgent",
		Reason:      "urgent fix while paused",
		RequestedBy: "alice",
	})
	problem := branchInvariantsRequireProblem(t, submitRes, apperr.InvalidState)
	if !strings.Contains(strings.ToLower(problem.Title+" "+problem.Detail), "paused") {
		t.Fatalf("paused urgent submit problem = title %q detail %q, want paused detail", problem.Title, problem.Detail)
	}
	problem.requireNoExtensions(t)
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_segments"); got != 0 {
		t.Fatalf("segments after paused urgent submit = %d, want 0", got)
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_targets WHERE target = ? AND paused = 1", "main"); got != 1 {
		t.Fatalf("paused targets after urgent submit = %d, want 1", got)
	}
}

func branchInvariantsBrokenRetry(t *testing.T) {
	f, git, base := branchInvariantsStart(t)
	api := &branchInvariantsAPI{t: t, f: f}
	f.GitHub().SetProtection(branchInvariantsProject, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	branch := "train/main/inv-broken"
	head := git.commitFrom(branch, base, "broken target segment")
	resp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "alice",
	})
	if resp.SegmentID != 1 || resp.State != "accepted" || resp.Position != 1 {
		t.Fatalf("submit response = %+v, want segment 1 accepted position 1", resp)
	}
	branchInvariantsSync(t, f, "main")
	segment := branchInvariantsFindSegment(t, f.Status(branchInvariantsProject, "main"), resp.SegmentID)
	if segment.State != "checking" || segment.CheckPR == nil {
		t.Fatalf("segment before check failure = %+v, want checking with check_pr", segment)
	}

	const suiteID int64 = 8101
	const runID int64 = 9101
	runURL := "https://github.example/example/project/actions/runs/9101"
	f.GitHub().SetWorkflowRuns(branchInvariantsProject, fakegithub.WorkflowRun{
		ID:           runID,
		Name:         "ci",
		Event:        "pull_request",
		Status:       "completed",
		Conclusion:   "failure",
		HeadSHA:      head,
		CheckSuiteID: suiteID,
		RunAttempt:   1,
		URL:          runURL,
		PullRequests: []int{*segment.CheckPR},
	})
	f.GitHub().SetJobs(branchInvariantsProject, runID, fakegithub.Job{
		ID:         9201,
		RunID:      runID,
		Name:       "unit",
		Status:     "completed",
		Conclusion: "failure",
		Labels:     []string{"ubuntu-latest"},
	})
	f.GitHub().SetChecks(branchInvariantsProject, head, fakegithub.CheckRun{
		ID:           7101,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "failure",
		CheckSuiteID: suiteID,
	})
	branchInvariantsSync(t, f, "main")
	segment = branchInvariantsFindSegment(t, f.Status(branchInvariantsProject, "main"), resp.SegmentID)
	if segment.State != "failed" || segment.Failure == nil || len(segment.Failure.Checks) != 1 {
		t.Fatalf("segment after check failure = %+v, want failed with one check", segment)
	}
	check := segment.Failure.Checks[0]
	if check.Check != "unit" || check.Source != "check_run" || check.RunID == nil || *check.RunID != runID {
		t.Fatalf("failure check = %+v, want unit check_run on run %d", check, runID)
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ? AND github_run_id = ?", resp.SegmentID, runID); got != 1 {
		t.Fatalf("runs for segment = %d, want run %d recorded", got, runID)
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_failures WHERE segment_id = ? AND run_id IS NOT NULL", resp.SegmentID); got == 0 {
		t.Fatal("failure rows have no run_id, retry would not distinguish broken target refusal")
	}

	f.GitHub().SetChecks(branchInvariantsProject, base, fakegithub.CheckRun{
		ID:           7102,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "failure",
		CheckSuiteID: suiteID + 1,
	})
	branchInvariantsSync(t, f, "main")
	statusBefore := f.Status(branchInvariantsProject, "main")
	if statusBefore.Broken == nil {
		t.Fatalf("status after target check failure = %+v, want broken", statusBefore)
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_targets WHERE target = ? AND broken_at IS NOT NULL", "main"); got != 1 {
		t.Fatalf("broken target rows = %d, want 1", got)
	}
	eventsBefore := api.events("main")

	retryRes := api.retryResponse(resp.SegmentID, "alice")
	problem := branchInvariantsRequireProblem(t, retryRes, apperr.InvalidState)
	if !strings.Contains(strings.ToLower(problem.Title+" "+problem.Detail), "broken") {
		t.Fatalf("broken target retry problem = title %q detail %q, want broken detail", problem.Title, problem.Detail)
	}
	problem.requireNoExtensions(t)
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if state := branchInvariantsSegmentState(t, f, resp.SegmentID); state != "failed" {
		t.Fatalf("segment state after refused retry = %q, want failed", state)
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_actions WHERE kind = ?", "rerun_failed_jobs"); got != 0 {
		t.Fatalf("rerun_failed_jobs actions after refused retry = %d, want 0", got)
	}
}

func branchInvariantsLandedCancel(t *testing.T) {
	f, git, base := branchInvariantsStart(t)
	api := &branchInvariantsAPI{t: t, f: f}
	f.GitHub().SetProtection(branchInvariantsProject, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetChecks(branchInvariantsProject, base, fakegithub.CheckRun{
		ID:           7300,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "success",
		CheckSuiteID: 8300,
	})
	branch := "train/main/inv-landed"
	head := git.commitFrom(branch, base, "landed segment")
	resp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: branch, Head: head, Base: base, RequestedBy: "alice",
	})
	if resp.SegmentID != 1 || resp.State != "accepted" || resp.Position != 1 {
		t.Fatalf("submit response = %+v, want segment 1 accepted position 1", resp)
	}
	branchInvariantsSync(t, f, "main")
	segment := branchInvariantsFindSegment(t, f.Status(branchInvariantsProject, "main"), resp.SegmentID)
	if segment.State != "checking" {
		t.Fatalf("segment before passing checks = %q, want checking", segment.State)
	}
	f.GitHub().SetChecks(branchInvariantsProject, head, fakegithub.CheckRun{
		ID:           7301,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "success",
		CheckSuiteID: 8301,
	})
	branchInvariantsSync(t, f, "main")
	if state := branchInvariantsSegmentState(t, f, resp.SegmentID); state != "landed" {
		t.Fatalf("segment state after passing checks = %q, want landed", state)
	}
	if remote, ok := f.Repo(branchInvariantsProject).RemoteHead("main"); !ok || remote != head {
		t.Fatalf("remote main head = %q (exists=%t), want %s", remote, ok, head)
	}
	statusBefore := f.Status(branchInvariantsProject, "main")
	if statusBefore.TargetHead != head || statusBefore.NextBase != head || len(statusBefore.Segments) != 0 {
		t.Fatalf("status after landing = %+v, want target_head and next_base %s with no open segments", statusBefore, head)
	}
	eventsBefore := api.events("main")

	cancelRes := api.cancelResponse(resp.SegmentID, "cancel after landing", "alice")
	problem := branchInvariantsRequireProblem(t, cancelRes, apperr.InvalidState)
	if !strings.Contains(strings.ToLower(problem.Title+" "+problem.Detail), "landed") {
		t.Fatalf("landed cancel problem = title %q detail %q, want landed detail", problem.Title, problem.Detail)
	}
	problem.requireNoExtensions(t)
	branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
	branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	if state := branchInvariantsSegmentState(t, f, resp.SegmentID); state != "landed" {
		t.Fatalf("segment state after refused cancel = %q, want landed", state)
	}
	if remote, ok := f.Repo(branchInvariantsProject).RemoteHead("main"); !ok || remote != head {
		t.Fatalf("remote main head after refused cancel = %q (exists=%t), want %s", remote, ok, head)
	}
}

func branchInvariantsVoidedCancel(t *testing.T) {
	f, git, base := branchInvariantsStart(t)
	api := &branchInvariantsAPI{t: t, f: f}
	firstBranch := "train/main/inv-void-1"
	firstHead := git.commitFrom(firstBranch, base, "void first")
	secondBranch := "train/main/inv-void-2"
	secondHead := git.commitFrom(secondBranch, firstHead, "void second")
	firstResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: firstBranch, Head: firstHead, Base: base, RequestedBy: "alice",
	})
	if firstResp.SegmentID != 1 || firstResp.State != "accepted" || firstResp.Position != 1 {
		t.Fatalf("first submit response = %+v, want segment 1 accepted position 1", firstResp)
	}
	secondResp := api.requireSubmit(branchInvariantsSubmitRequest{
		Target: "main", Branch: secondBranch, Head: secondHead, Base: firstHead, RequestedBy: "bob",
	})
	if secondResp.SegmentID != 2 || secondResp.State != "accepted" || secondResp.Position != 2 {
		t.Fatalf("second submit response = %+v, want segment 2 accepted position 2", secondResp)
	}

	cancelResp := api.requireCancel(firstResp.SegmentID, "withdraw", "alice")
	if cancelResp.NextBase != base || !reflect.DeepEqual(cancelResp.VoidedSegments, []int64{1, 2}) {
		t.Fatalf("cancel response = %+v, want next_base %s voiding [1 2]", cancelResp, base)
	}
	events := api.events("main")
	if len(events.Events) != 4 {
		t.Fatalf("events after cancel cascade = %d, want 4", len(events.Events))
	}
	voided := branchInvariantsEventsByType(events.Events, "segment_voided")
	if len(voided) != 2 {
		t.Fatalf("segment_voided events = %d, want 2", len(voided))
	}
	wantBranches := []string{firstBranch, secondBranch}
	wantHeads := []string{firstHead, secondHead}
	wantReasons := []string{"cancelled", "superseded"}
	for i, event := range voided {
		id := int64(i + 1)
		if event.SegmentID != id {
			t.Fatalf("voided event %d segment_id = %d, want %d", i, event.SegmentID, id)
		}
		if event.Target != "main" {
			t.Fatalf("voided event segment %d target = %q, want main", id, event.Target)
		}
		if event.Reason != wantReasons[i] {
			t.Fatalf("segment %d void reason = %q, want %q", id, event.Reason, wantReasons[i])
		}
		if event.NextBase != base {
			t.Fatalf("segment %d void next_base = %q, want common next_base %q", id, event.NextBase, base)
		}
		if event.ReasonDetail != "withdraw" {
			t.Fatalf("segment %d void reason_detail = %q, want withdraw", id, event.ReasonDetail)
		}
		if event.By != "alice" {
			t.Fatalf("segment %d void by = %q, want alice", id, event.By)
		}
		if event.Branch != wantBranches[i] {
			t.Fatalf("segment %d void branch = %q, want %q", id, event.Branch, wantBranches[i])
		}
		if event.Head != wantHeads[i] {
			t.Fatalf("segment %d void head = %q, want %q", id, event.Head, wantHeads[i])
		}
		if state, ended := branchInvariantsSegmentEnded(t, f, id); state != "voided" || !ended {
			t.Fatalf("segment %d row state=%q ended=%t, want voided and ended", id, state, ended)
		}
	}

	statusBefore := f.Status(branchInvariantsProject, "main")
	eventsBefore := events
	for _, id := range []int64{firstResp.SegmentID, secondResp.SegmentID} {
		cancelRes := api.cancelResponse(id, "cancel again", "alice")
		problem := branchInvariantsRequireProblem(t, cancelRes, apperr.InvalidState)
		if !strings.Contains(strings.ToLower(problem.Title+" "+problem.Detail), "voided") {
			t.Fatalf("voided cancel problem for segment %d = title %q detail %q, want voided detail", id, problem.Title, problem.Detail)
		}
		problem.requireNoExtensions(t)
		branchInvariantsRequireStatusUnchanged(t, statusBefore, f.Status(branchInvariantsProject, "main"))
		branchInvariantsRequireEventsUnchanged(t, eventsBefore, api.events("main"))
	}
	if got := branchInvariantsQueryInt(t, f, "SELECT COUNT(*) FROM train_segments WHERE state = 'voided' AND ended IS NOT NULL"); got != 2 {
		t.Fatalf("voided ended segments = %d, want 2", got)
	}
}

func branchInvariantsStart(t *testing.T, extra ...trainFixtureOption) (*trainFixture, *branchInvariantsGit, string) {
	t.Helper()
	options := []trainFixtureOption{
		withTrainWritable(branchInvariantsProject),
		withTrainFixtureTimeout(branchInvariantsTimeout),
	}
	options = append(options, extra...)
	f := newTrainFixture(t, options...)
	f.Start()
	f.Register(branchInvariantsProject, "main")
	f.SyncTrain(branchInvariantsProject, "main")
	status := f.Status(branchInvariantsProject, "main")
	base := status.TargetHead
	if base == "" || status.NextBase != base {
		t.Fatalf("initial main status = %+v, want target_head and next_base set", status)
	}
	if head, ok := f.Repo(branchInvariantsProject).RemoteHead("main"); !ok || status.TargetHead != head {
		t.Fatalf("initial target_head = %q, want main head %q (ok=%t)", status.TargetHead, head, ok)
	}
	return f, branchInvariantsNewGit(t, f), base
}

func branchInvariantsSync(t *testing.T, f *trainFixture, target string) {
	t.Helper()
	f.SyncTrain(branchInvariantsProject, target)
}

type branchInvariantsAPI struct {
	t      *testing.T
	f      *trainFixture
	target string
}

func (a *branchInvariantsAPI) do(method, path string, body any) trainFixtureResponse {
	a.t.Helper()
	return a.f.Request(method, trainFixtureProjectPath(path, branchInvariantsProject), nil, body)
}

func (a *branchInvariantsAPI) submitResponse(request branchInvariantsSubmitRequest) trainFixtureResponse {
	a.t.Helper()
	return a.do(http.MethodPost, "/api/v1/trains/submit", request)
}

func (a *branchInvariantsAPI) submit(request branchInvariantsSubmitRequest) (int, []byte) {
	a.t.Helper()
	res := a.submitResponse(request)
	return res.Status, res.Body
}

func (a *branchInvariantsAPI) requireSubmit(request branchInvariantsSubmitRequest) train.SubmitResponse {
	a.t.Helper()
	status, body := a.submit(request)
	if status != http.StatusOK {
		a.t.Fatalf("train.submit = %d body=%s, want 200", status, body)
	}
	return branchInvariantsDecode[train.SubmitResponse](a.t, body)
}

func (a *branchInvariantsAPI) cancelResponse(id int64, reason, requestedBy string) trainFixtureResponse {
	a.t.Helper()
	return a.do(http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", id), map[string]string{
		"reason":       reason,
		"requested_by": requestedBy,
	})
}

func (a *branchInvariantsAPI) cancel(id int64, reason, requestedBy string) (int, []byte) {
	a.t.Helper()
	res := a.cancelResponse(id, reason, requestedBy)
	return res.Status, res.Body
}

func (a *branchInvariantsAPI) requireCancel(id int64, reason, requestedBy string) train.CancelResponse {
	a.t.Helper()
	status, body := a.cancel(id, reason, requestedBy)
	if status != http.StatusOK {
		a.t.Fatalf("train.cancel(%d) = %d body=%s, want 200", id, status, body)
	}
	return branchInvariantsDecode[train.CancelResponse](a.t, body)
}

func (a *branchInvariantsAPI) retryResponse(id int64, requestedBy string) trainFixtureResponse {
	a.t.Helper()
	return a.do(http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/retry", id), map[string]string{
		"requested_by": requestedBy,
	})
}

func (a *branchInvariantsAPI) pause(target, reason, requestedBy string) train.PauseResponse {
	a.t.Helper()
	res := a.do(http.MethodPost, "/api/v1/trains/"+trainFixtureTargetPath(target)+"/pause", map[string]string{
		"reason":       reason,
		"requested_by": requestedBy,
	})
	if res.Status != http.StatusOK {
		a.t.Fatalf("train.pause(%s) = %d body=%s, want 200", target, res.Status, res.Body)
	}
	return branchInvariantsDecode[train.PauseResponse](a.t, res.Body)
}

func (a *branchInvariantsAPI) events(target string) train.EventsResponse {
	a.t.Helper()
	return a.f.Events(branchInvariantsProject, target, 0, 1000)
}

type branchInvariantsSubmitRequest struct {
	Target      string `json:"target"`
	Branch      string `json:"branch"`
	Head        string `json:"head"`
	Base        string `json:"base"`
	Tag         string `json:"tag,omitempty"`
	RequestedBy string `json:"requested_by"`
	Mode        string `json:"mode,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

type branchInvariantsProblem struct {
	Type       string
	Title      string
	Detail     string
	Status     int
	Extensions map[string]any
}

func branchInvariantsDecode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decoding response %q: %v", body, err)
	}
	return value
}

func branchInvariantsRequireProblem(t *testing.T, res trainFixtureResponse, wantCode apperr.Code) *branchInvariantsProblem {
	t.Helper()
	wantStatus := apperr.Status(wantCode)
	if res.Status != wantStatus {
		t.Fatalf("problem HTTP status = %d body=%s, want %d for code %s", res.Status, res.Body, wantStatus, wantCode)
	}
	if contentType := res.Header.Get("Content-Type"); !apperr.IsProblemMediaType(contentType) {
		t.Fatalf("problem Content-Type = %q, want %s; body=%s", contentType, apperr.MediaType, res.Body)
	}
	doc, ok := apperr.DecodeDocument(res.Body)
	if !ok {
		t.Fatalf("decoding problem body %q: not a problem document", res.Body)
	}
	if !apperr.InNamespace(doc.Type) {
		t.Fatalf("problem type = %q, want urn:devflow namespace; body=%s", doc.Type, res.Body)
	}
	code, known := apperr.FromType(doc.Type)
	if !known || code != wantCode {
		t.Fatalf("problem type = %q (code %q known=%t), want code %s; body=%s", doc.Type, code, known, wantCode, res.Body)
	}
	if doc.Status != wantStatus {
		t.Fatalf("problem status = %d body=%s, want %d", doc.Status, res.Body, wantStatus)
	}
	if doc.Title == "" {
		t.Fatalf("problem title is empty: %s", res.Body)
	}
	extensions := make(map[string]any, len(doc.Ext))
	for key, value := range doc.Ext {
		extensions[key] = value
	}
	return &branchInvariantsProblem{
		Type:       doc.Type,
		Title:      doc.Title,
		Detail:     doc.Detail,
		Status:     doc.Status,
		Extensions: extensions,
	}
}

func (p *branchInvariantsProblem) requireString(t *testing.T, key, want string) {
	t.Helper()
	value, ok := p.Extensions[key]
	if !ok {
		t.Fatalf("problem %s missing extension %q; extensions=%v", p.Type, key, p.Extensions)
	}
	got, ok := value.(string)
	if !ok || got != want {
		t.Fatalf("problem extension %q = %v, want %q", key, value, want)
	}
}

func (p *branchInvariantsProblem) requireInt(t *testing.T, key string, want int64) {
	t.Helper()
	value, ok := p.Extensions[key]
	if !ok {
		t.Fatalf("problem %s missing extension %q; extensions=%v", p.Type, key, p.Extensions)
	}
	got, ok := branchInvariantsInt64Value(value)
	if !ok || got != want {
		t.Fatalf("problem extension %q = %v, want %d", key, value, want)
	}
}

func (p *branchInvariantsProblem) requireStrings(t *testing.T, key string, want []string) {
	t.Helper()
	value, ok := p.Extensions[key]
	if !ok {
		t.Fatalf("problem %s missing extension %q; extensions=%v", p.Type, key, p.Extensions)
	}
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("problem extension %q = %T %v, want string array", key, value, value)
	}
	got := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("problem extension %q contains %T %v, want string", key, item, item)
		}
		got = append(got, text)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("problem extension %q = %v, want %v", key, got, want)
	}
}

func (p *branchInvariantsProblem) requireAbsent(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if value, ok := p.Extensions[key]; ok {
			t.Fatalf("problem %s unexpectedly has extension %q=%v", p.Type, key, value)
		}
	}
}

func (p *branchInvariantsProblem) requireNoExtensions(t *testing.T) {
	t.Helper()
	if len(p.Extensions) != 0 {
		t.Fatalf("problem %s extensions = %v, want none", p.Type, p.Extensions)
	}
}

func branchInvariantsInt64Value(value any) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		if typed != float64(int64(typed)) {
			return 0, false
		}
		return int64(typed), true
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case json.Number:
		number, err := typed.Int64()
		return number, err == nil
	default:
		return 0, false
	}
}

func branchInvariantsFindSegment(t *testing.T, status train.StatusResponse, id int64) train.SegmentStatus {
	t.Helper()
	for _, segment := range status.Segments {
		if segment.SegmentID == id {
			return segment
		}
	}
	t.Fatalf("segment %d not found in status %+v", id, status)
	return train.SegmentStatus{}
}

func branchInvariantsSegmentIDs(status train.StatusResponse) []int64 {
	ids := make([]int64, 0, len(status.Segments))
	for _, segment := range status.Segments {
		ids = append(ids, segment.SegmentID)
	}
	return ids
}

func branchInvariantsRequireStatusUnchanged(t *testing.T, before, after train.StatusResponse) {
	t.Helper()
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("status changed:\nbefore=%+v\nafter=%+v", before, after)
	}
}

func branchInvariantsRequireEventsUnchanged(t *testing.T, before, after train.EventsResponse) {
	t.Helper()
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("events changed:\nbefore=%+v\nafter=%+v", before, after)
	}
}

func branchInvariantsEventsByType(events []train.Event, eventType string) []train.Event {
	matched := make([]train.Event, 0)
	for _, event := range events {
		if event.Type == eventType {
			matched = append(matched, event)
		}
	}
	return matched
}

func branchInvariantsEventForSegment(t *testing.T, events []train.Event, eventType string, segmentID int64) train.Event {
	t.Helper()
	matched := make([]train.Event, 0, 1)
	for _, event := range events {
		if event.Type == eventType && event.SegmentID == segmentID {
			matched = append(matched, event)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("events of type %q for segment %d = %d, want 1; all=%+v", eventType, segmentID, len(matched), events)
	}
	return matched[0]
}

func branchInvariantsQueryInt(t *testing.T, f *trainFixture, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := f.DB().QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}

func branchInvariantsSegmentState(t *testing.T, f *trainFixture, id int64) string {
	t.Helper()
	state, _ := branchInvariantsSegmentEnded(t, f, id)
	return state
}

func branchInvariantsSegmentEnded(t *testing.T, f *trainFixture, id int64) (string, bool) {
	t.Helper()
	var state string
	var ended int
	if err := f.DB().QueryRow("SELECT state, ended IS NOT NULL FROM train_segments WHERE id = ?", id).Scan(&state, &ended); err != nil {
		t.Fatalf("reading segment %d row: %v", id, err)
	}
	return state, ended != 0
}

func branchInvariantsFakePulls(f *trainFixture) map[int]fakegithub.PullRequest {
	pulls := make(map[int]fakegithub.PullRequest)
	for _, pull := range f.GitHub().PullRequests(branchInvariantsProject) {
		pulls[pull.Number] = pull
	}
	return pulls
}

func branchInvariantsPullCloseRequested(f *trainFixture, number int) bool {
	path := fmt.Sprintf("/repos/%s/pulls/%d", branchInvariantsProject, number)
	for _, request := range f.GitHub().Requests() {
		if request.Method != http.MethodPatch || request.Path != path {
			continue
		}
		var payload struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(request.Body, &payload); err != nil {
			continue
		}
		if payload.State == "closed" {
			return true
		}
	}
	return false
}

func branchInvariantsRequestCount(f *trainFixture, method, path string) int {
	count := 0
	for _, request := range f.GitHub().Requests() {
		if request.Method == method && request.Path == path {
			count++
		}
	}
	return count
}

type branchInvariantsRunInfo struct {
	RunAttempt int    `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

func branchInvariantsFakeRun(t *testing.T, f *trainFixture, runID int64) branchInvariantsRunInfo {
	t.Helper()
	path := fmt.Sprintf("/repos/%s/actions/runs/%d", branchInvariantsProject, runID)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, f.GitHub().URL()+path, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", path, err)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading GET %s response: %v", path, readErr)
	}
	if closeErr != nil {
		t.Fatalf("closing GET %s response: %v", path, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fake run %d answered %d: %s", runID, resp.StatusCode, body)
	}
	var info branchInvariantsRunInfo
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatalf("decoding fake run %d %s: %v", runID, body, err)
	}
	return info
}

type branchInvariantsGit struct {
	t     *testing.T
	f     *trainFixture
	clone string
}

func branchInvariantsNewGit(t *testing.T, f *trainFixture) *branchInvariantsGit {
	t.Helper()
	return &branchInvariantsGit{t: t, f: f, clone: f.Repo(branchInvariantsProject).Clone("branch-invariants")}
}

func (g *branchInvariantsGit) commitFrom(branch, base, content string) string {
	g.t.Helper()
	repo := g.f.Repo(branchInvariantsProject)
	if _, err := repo.Git(g.clone, "checkout", "-q", "-B", branch, base); err != nil {
		g.t.Fatalf("git checkout -B %s %s: %v", branch, base, err)
	}
	head := repo.Commit(g.clone, map[string]string{
		"branch-invariants/" + branchInvariantsFileKey(branch) + ".txt": content + "\n",
	})
	repo.Push(g.clone, branch)
	return head
}

func (g *branchInvariantsGit) createBranch(branch, base string) {
	g.t.Helper()
	repo := g.f.Repo(branchInvariantsProject)
	if _, err := repo.Git(g.clone, "checkout", "-q", "-B", branch, base); err != nil {
		g.t.Fatalf("git checkout -B %s %s: %v", branch, base, err)
	}
	repo.Push(g.clone, branch)
}

func (g *branchInvariantsGit) forcePush(branch, base, content string) string {
	g.t.Helper()
	repo := g.f.Repo(branchInvariantsProject)
	const rewriteBranch = "branch-invariants-rewrite"
	if _, err := repo.Git(g.clone, "checkout", "-q", "-B", rewriteBranch, base); err != nil {
		g.t.Fatalf("git checkout -B %s %s: %v", rewriteBranch, base, err)
	}
	head := repo.Commit(g.clone, map[string]string{
		"branch-invariants/" + branchInvariantsFileKey(branch) + ".txt": content + "\n",
	})
	refspec := "refs/heads/" + rewriteBranch + ":refs/heads/" + branch
	if _, err := repo.Git(g.clone, "push", "-q", "--force", "origin", refspec); err != nil {
		g.t.Fatalf("git push --force %s: %v", refspec, err)
	}
	return head
}

func (g *branchInvariantsGit) mergeBranch(into, from, base string) string {
	g.t.Helper()
	g.commitFrom(from, base, "merge side change")
	g.commitFrom(into, base, "merge main change")
	repo := g.f.Repo(branchInvariantsProject)
	if _, err := repo.Git(g.clone, "merge", "--no-ff", "-m", "fixture merge "+from+" into "+into, from); err != nil {
		g.t.Fatalf("git merge %s into %s: %v", from, into, err)
	}
	output, err := repo.Git(g.clone, "rev-parse", "HEAD")
	if err != nil {
		g.t.Fatalf("git rev-parse HEAD: %v", err)
	}
	head := strings.TrimSpace(output)
	repo.Push(g.clone, into)
	return head
}

func branchInvariantsFileKey(branch string) string {
	return strings.NewReplacer("/", "_", "~", "_").Replace(branch)
}
