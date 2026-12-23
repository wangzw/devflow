package l3

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

// TestExternalChangeVoidsOpenSegments checks a direct target push voids all open segments with a new next_base and records both heads.
func TestExternalChangeVoidsOpenSegments(t *testing.T) {
	f := wi435Start(t)
	wi435Sync(t, f)
	repo := f.Repo(wi435Project)
	base, ok := repo.RemoteHead("main")
	if !ok {
		t.Fatal("remote main branch is missing")
	}
	initial := wi435Status(t, f)
	if initial.TargetHead != base || initial.NextBase != base || len(initial.Segments) != 0 {
		t.Fatalf("initial status = %+v, want clean target %s", initial, base)
	}

	session := wi435NewSession(t, f, "external-session")
	branch1, branch2 := "train/main/external-1", "train/main/external-2"
	head1 := session.commit(branch1, map[string]string{"external/one.txt": "one\n"})
	session.push(branch1)
	head2 := session.commit(branch2, map[string]string{"external/two.txt": "two\n"})
	session.push(branch2)

	first := wi435Submit(t, f, wi435SubmitBodyFor(branch1, head1, base, "external-1", "engineer/session-a"))
	if first.SegmentID != 1 || first.State != "accepted" || first.Position != 1 {
		t.Fatalf("segment 1 submit response = %+v, want accepted at position 1", first)
	}
	second := wi435Submit(t, f, wi435SubmitBodyFor(branch2, head2, head1, "external-2", "engineer/session-b"))
	if second.SegmentID != 2 || second.State != "accepted" || second.Position != 2 {
		t.Fatalf("segment 2 submit response = %+v, want accepted at position 2", second)
	}

	externalHead := session.commit("main", map[string]string{"external/direct.txt": "direct\n"})
	if externalHead == base || externalHead == head2 {
		t.Fatalf("external head %s collides with fixture or segment head", externalHead)
	}
	session.push("main")
	wi435Sync(t, f)

	snapshot := wi435Status(t, f)
	snapshotCursor := f.EventCursor(wi435Project, wi435Target)
	if snapshot.TargetHead != externalHead || snapshot.NextBase != externalHead || snapshot.Broken != nil || len(snapshot.Segments) != 0 {
		t.Fatalf("status after external change = target_head %q next_base %q broken=%+v segments=%d, want new head %s and empty queue",
			snapshot.TargetHead, snapshot.NextBase, snapshot.Broken, len(snapshot.Segments), externalHead)
	}
	wi435RequireSegmentState(t, f, 1, "voided")
	wi435RequireSegmentState(t, f, 2, "voided")
	remoteHead, ok := repo.RemoteHead("main")
	if !ok || remoteHead != externalHead {
		t.Fatalf("remote main head = %q (ok=%v), want %s", remoteHead, ok, externalHead)
	}
	mainPatchPath := fmt.Sprintf("/repos/%s/git/refs/heads/main", wi435Project)
	if count := wi435RequestCount(f, http.MethodPatch, mainPatchPath); count != 0 {
		t.Fatalf("external change issued %d landing PATCH requests, want 0", count)
	}

	page := wi435Events(t, f, 0, 1000)
	if page.HasMore {
		t.Fatal("event page unexpectedly truncated")
	}
	events := page.Events
	wantTypes := []string{"segment_accepted", "segment_accepted", "segment_voided", "segment_voided", "target_changed_externally"}
	if len(events) != len(wantTypes) {
		t.Fatalf("events len = %d, want %d; events=%+v", len(events), len(wantTypes), events)
	}
	for i, wantType := range wantTypes {
		if events[i].Type != wantType || events[i].Target != wi435Target || events[i].SchemaVersion != 1 {
			t.Fatalf("event %d = %+v, want %s for main schema 1", i, events[i], wantType)
		}
	}
	if page.NextCursor != events[len(events)-1].ID || page.NextCursor != snapshotCursor {
		t.Fatalf("next_cursor = %d snapshot cursor = %d last event = %d", page.NextCursor, snapshotCursor, events[len(events)-1].ID)
	}
	for i, id := range []int64{1, 2} {
		event := events[2+i]
		if event.SegmentID != id {
			t.Fatalf("segment_voided %d event = %+v, want segment %d", i, event, id)
		}
		if event.Reason != "target_changed" || event.ReasonDetail != "" || event.By != "system" || event.NextBase != externalHead {
			t.Fatalf("segment_voided %d = %+v, want target_changed by system next_base %s", i, event, externalHead)
		}
	}
	if events[2].Head != head1 || events[3].Head != head2 {
		t.Fatalf("segment_voided heads = %q/%q, want %s/%s", events[2].Head, events[3].Head, head1, head2)
	}
	changed := events[4]
	if changed.SegmentID != 0 {
		t.Fatalf("target_changed_externally carries segment_id %d", changed.SegmentID)
	}
	if changed.PreviousHead != base || changed.NewHead != externalHead || !slices.Equal(changed.VoidedSegments, []int64{1, 2}) {
		t.Fatalf("target_changed_externally = %+v, want previous %s new %s voided [1 2]", changed, base, externalHead)
	}
}

type wi435SyncResult struct {
	status int
	body   []byte
	err    error
}

func wi435MainPatches(t *testing.T, f *trainFixture) []struct {
	SHA    string
	Force  bool
	Status int
} {
	t.Helper()
	path := fmt.Sprintf("/repos/%s/git/refs/heads/main", wi435Project)
	out := make([]struct {
		SHA    string
		Force  bool
		Status int
	}, 0)
	for _, request := range f.GitHub().Requests() {
		if request.Method != http.MethodPatch || request.Path != path {
			continue
		}
		var body struct {
			SHA   string `json:"sha"`
			Force bool   `json:"force"`
		}
		if err := json.Unmarshal(request.Body, &body); err != nil {
			t.Fatalf("decoding landing PATCH body %q: %v", request.Body, err)
		}
		out = append(out, struct {
			SHA    string
			Force  bool
			Status int
		}{SHA: body.SHA, Force: body.Force, Status: request.Status})
	}
	return out
}

func wi435LandActionResults(t *testing.T, f *trainFixture) []map[string]any {
	t.Helper()
	rows, err := f.DB().Query(`SELECT status, result FROM train_actions WHERE kind = 'land' ORDER BY id`)
	if err != nil {
		t.Fatalf("querying land actions: %v", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var status, result string
		if err := rows.Scan(&status, &result); err != nil {
			t.Fatalf("scanning land action: %v", err)
		}
		entry := map[string]any{"status": status}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(result), &decoded); err != nil {
			t.Fatalf("decoding land action result %q: %v", result, err)
		}
		entry["result"] = decoded
		out = append(out, entry)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading land actions: %v", err)
	}
	return out
}

// TestNonFastForwardLandingConflictReconciles checks a target advanced before landing PATCH yields 422, one PATCH, preserved target content and later reconciliation.
func TestNonFastForwardLandingConflictReconciles(t *testing.T) {
	f := wi435Start(t)
	gh := f.GitHub()
	gh.SetProtection(wi435Project, "main", fakegithub.RequiredCheck{Context: "unit"})
	wi435Sync(t, f)
	repo := f.Repo(wi435Project)
	base, ok := repo.RemoteHead("main")
	if !ok {
		t.Fatal("remote main branch is missing")
	}
	initial := wi435Status(t, f)
	if initial.TargetHead != base || initial.NextBase != base || len(initial.Segments) != 0 {
		t.Fatalf("initial status = %+v, want clean target %s", initial, base)
	}

	session := wi435NewSession(t, f, "nff-session")
	branch := "train/main/nff-segment"
	segmentHead := session.commit(branch, map[string]string{"nff/segment.txt": "segment\n"})
	session.push(branch)
	submitted := wi435Submit(t, f, wi435SubmitBodyFor(branch, segmentHead, base, "nff", "engineer/session-nff"))
	if submitted.SegmentID != 1 || submitted.State != "accepted" || submitted.Position != 1 {
		t.Fatalf("submit response = %+v, want accepted segment 1", submitted)
	}
	wi435Sync(t, f)
	snapshot := wi435Status(t, f)
	if len(snapshot.Segments) != 1 {
		t.Fatalf("segments after check start = %+v, want one", snapshot.Segments)
	}
	segment := snapshot.Segments[0]
	if segment.State != "checking" || segment.CheckPR == nil {
		t.Fatalf("segment after check start = %+v, want checking with check request", segment)
	}
	gh.SetChecks(wi435Project, segmentHead, fakegithub.CheckRun{ID: 9001, Name: "unit", Status: "completed", Conclusion: "success"})

	externalSession := wi435NewSession(t, f, "nff-external")
	externalHead := externalSession.commit("external-main", map[string]string{"external.txt": "direct\n"})
	reached := make(chan struct{})
	releaseCh := make(chan struct{})
	var reachedOnce, releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseCh) })
	}
	defer release()
	endpoint := fmt.Sprintf("PATCH /repos/%s/git/refs/heads/main", wi435Project)
	gh.KillOn(endpoint, func() {
		reachedOnce.Do(func() {
			close(reached)
			<-releaseCh
		})
	})

	resultCh := make(chan wi435SyncResult, 1)
	go func() {
		res, err := f.DoRequest(http.MethodPost, wi435Path("/api/v1/trains/targets/main/sync"), nil, nil)
		resultCh <- wi435SyncResult{status: res.Status, body: res.Body, err: err}
	}()
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		t.Fatal("landing PATCH hook did not fire")
	}
	externalSession.forcePush("external-main", "main")
	release()
	select {
	case result := <-resultCh:
		if result.err != nil || result.status != http.StatusOK {
			t.Fatalf("conflict sync result = status %d err=%v body=%s, want 200", result.status, result.err, result.body)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("conflict sync did not finish")
	}
	f.WaitTrainIdle()

	snapshot = wi435Status(t, f)
	if snapshot.TargetHead != base || snapshot.NextBase != segmentHead || len(snapshot.Segments) != 1 {
		t.Fatalf("status after 422 = target_head %q next_base %q segments=%d, want unchanged target %s and passed segment",
			snapshot.TargetHead, snapshot.NextBase, len(snapshot.Segments), base)
	}
	if got := snapshot.Segments[0]; got.SegmentID != 1 || got.State != "passed" {
		t.Fatalf("segment after 422 = %+v, want passed", got)
	}
	remoteHead, ok := repo.RemoteHead("main")
	if !ok || remoteHead != externalHead || remoteHead == segmentHead {
		t.Fatalf("remote main head = %q (ok=%v), want external head %s", remoteHead, ok, externalHead)
	}
	patches := wi435MainPatches(t, f)
	if len(patches) != 1 {
		t.Fatalf("landing PATCHes after 422 = %+v, want exactly one", patches)
	}
	if patches[0].SHA != segmentHead || patches[0].Force || patches[0].Status != http.StatusUnprocessableEntity {
		t.Fatalf("landing PATCH = %+v, want fast-forward to %s rejected with 422", patches[0], segmentHead)
	}
	landActions := wi435LandActionResults(t, f)
	if len(landActions) != 1 {
		t.Fatalf("land actions = %+v, want one", landActions)
	}
	if landActions[0]["status"] != "failed" {
		t.Fatalf("land action status = %v, want failed", landActions[0]["status"])
	}
	actionResult, ok := landActions[0]["result"].(map[string]any)
	if !ok || actionResult["error_kind"] != "conflict" {
		t.Fatalf("land action result = %#v, want conflict", landActions[0]["result"])
	}

	targetClone := wi435NewSession(t, f, "nff-target-content")
	externalData, err := os.ReadFile(filepath.Join(targetClone.dir, "external.txt"))
	if err != nil {
		t.Fatalf("reading target content from fresh clone: %v", err)
	}
	if string(externalData) != "direct\n" {
		t.Fatalf("target external.txt = %q, want direct content", externalData)
	}
	if _, err := os.Stat(filepath.Join(targetClone.dir, "nff", "segment.txt")); !os.IsNotExist(err) {
		t.Fatalf("target contains segment file after rejected landing: %v", err)
	}
	eventsAfterConflict := wi435Events(t, f, 0, 1000).Events
	if len(wi435EventsOfType(eventsAfterConflict, "segment_landed")) != 0 {
		t.Fatalf("segment_landed emitted after 422: %+v", eventsAfterConflict)
	}
	if len(wi435EventsOfType(eventsAfterConflict, "target_changed_externally")) != 0 {
		t.Fatalf("target_changed_externally emitted before reconciliation: %+v", eventsAfterConflict)
	}

	wi435Sync(t, f)
	snapshot = wi435Status(t, f)
	if snapshot.TargetHead != externalHead || snapshot.NextBase != externalHead || len(snapshot.Segments) != 0 || snapshot.Broken != nil {
		t.Fatalf("status after reconciliation = target_head %q next_base %q segments=%d broken=%+v, want external head %s",
			snapshot.TargetHead, snapshot.NextBase, len(snapshot.Segments), snapshot.Broken, externalHead)
	}
	wi435RequireSegmentState(t, f, 1, "voided")
	page := wi435Events(t, f, 0, 1000)
	if page.HasMore {
		t.Fatal("event page unexpectedly truncated")
	}
	voidedEvents := wi435EventsOfType(page.Events, "segment_voided")
	if len(voidedEvents) != 1 || voidedEvents[0].SegmentID != 1 {
		t.Fatalf("segment_voided events = %+v, want one for segment 1", voidedEvents)
	}
	if voidedEvents[0].Reason != "target_changed" || voidedEvents[0].By != "system" || voidedEvents[0].NextBase != externalHead {
		t.Fatalf("segment_voided = %+v, want target_changed by system next_base %s", voidedEvents[0], externalHead)
	}
	changedEvents := wi435EventsOfType(page.Events, "target_changed_externally")
	if len(changedEvents) != 1 {
		t.Fatalf("target_changed_externally events = %+v, want one", changedEvents)
	}
	changed := changedEvents[0]
	if changed.PreviousHead != base || changed.NewHead != externalHead || !slices.Equal(changed.VoidedSegments, []int64{1}) {
		t.Fatalf("target_changed_externally = %+v, want previous %s new %s voided [1]", changed, base, externalHead)
	}
	patches = wi435MainPatches(t, f)
	if len(patches) != 1 || patches[0].SHA != segmentHead {
		t.Fatalf("landing PATCHes after reconciliation = %+v, want only the original %s attempt", patches, segmentHead)
	}
	remoteHead, ok = repo.RemoteHead("main")
	if !ok || remoteHead != externalHead {
		t.Fatalf("remote main head after reconciliation = %q (ok=%v), want %s", remoteHead, ok, externalHead)
	}
}

func wi435WaitActions(t *testing.T, f *trainFixture) {
	t.Helper()
	f.WaitTrainIdle()
	var failed int
	if err := f.DB().QueryRow(`SELECT COUNT(*) FROM train_actions WHERE status = 'failed'`).Scan(&failed); err != nil {
		t.Fatalf("counting failed actions: %v", err)
	}
	if failed != 0 {
		t.Fatalf("failed train actions = %d, want 0", failed)
	}
}

func wi435Accept(t *testing.T, f *trainFixture, id int64, reason, requestedBy string) train.AcceptResponse {
	t.Helper()
	res := wi435Do(t, f, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/accept", id), map[string]any{
		"reason": reason, "requested_by": requestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("accept segment %d status = %d body=%s, want 200", id, res.Status, res.Body)
	}
	var accepted train.AcceptResponse
	res.DecodeJSON(t, &accepted)
	return accepted
}

// TestUrgentInsertionAndBreakageLifecycle checks breakage opening, normal pause, urgent insert voiding and ordering, repair landing and breakage closure.
func TestUrgentInsertionAndBreakageLifecycle(t *testing.T) {
	f := wi435Start(t, withTrainConfig(func(c *train.Config) {
		c.MaxConcurrentJobs = wi435IntPtr(2)
	}))
	gh := f.GitHub()
	wi435Sync(t, f)
	repo := f.Repo(wi435Project)
	base, ok := repo.RemoteHead("main")
	if !ok {
		t.Fatal("remote main branch is missing")
	}
	baseline := wi435Status(t, f)
	if baseline.TargetHead != base || baseline.NextBase != base || baseline.Broken != nil || len(baseline.Segments) != 0 {
		t.Fatalf("baseline status = %+v, want healthy %s with empty queue", baseline, base)
	}

	session := wi435NewSession(t, f, "urgent-chain-session")
	branch1 := "train/main/urgent-s1"
	branch2 := "train/main/urgent-s2"
	branch3 := "train/main/urgent-s3"
	branch4 := "train/main/urgent-s4"
	branch5 := "train/main/urgent-s5"
	head1 := session.commit(branch1, map[string]string{"urgent/s1.txt": "s1\n"})
	session.push(branch1)
	head2 := session.commit(branch2, map[string]string{"urgent/s2.txt": "s2\n"})
	session.push(branch2)
	head3 := session.commit(branch3, map[string]string{"urgent/s3.txt": "s3\n"})
	session.push(branch3)
	head4 := session.commit(branch4, map[string]string{"urgent/s4.txt": "s4\n"})
	session.push(branch4)
	head5 := session.commit(branch5, map[string]string{"urgent/s5.txt": "s5\n"})
	session.push(branch5)

	gh.SetChecks(wi435Project, head2, fakegithub.CheckRun{ID: 9002, Name: "unit", Status: "in_progress"})
	gh.SetChecks(wi435Project, head3, fakegithub.CheckRun{ID: 9003, Name: "unit", Status: "in_progress"})

	first := wi435Submit(t, f, wi435SubmitBodyFor(branch1, head1, base, "urgent-s1", "engineer/session-a"))
	if first.SegmentID != 1 || first.State != "accepted" || first.Position != 1 || len(first.VoidedSegments) != 0 {
		t.Fatalf("s1 submit response = %+v, want accepted first segment", first)
	}
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	snapshot := wi435Status(t, f)
	seg1 := wi435FindSegment(t, snapshot, 1)
	if seg1.State != "checking" || seg1.CheckPR == nil || snapshot.Broken != nil {
		t.Fatalf("s1 after first tick = %+v broken=%+v, want checking with check request", seg1, snapshot.Broken)
	}
	gh.SetChecks(wi435Project, head1, fakegithub.CheckRun{ID: 9001, Name: "unit", Status: "completed", Conclusion: "failure"})
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	snapshot = wi435Status(t, f)
	seg1 = wi435FindSegment(t, snapshot, 1)
	if seg1.State != "failed" || snapshot.Broken != nil {
		t.Fatalf("s1 after failure tick = %+v broken=%+v, want failed and healthy target", seg1, snapshot.Broken)
	}

	wi435Submit(t, f, wi435SubmitBodyFor(branch2, head2, head1, "urgent-s2", "engineer/session-b"))
	wi435Submit(t, f, wi435SubmitBodyFor(branch3, head3, head2, "urgent-s3", "engineer/session-c"))
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	snapshot = wi435Status(t, f)
	for _, id := range []int64{2, 3} {
		segment := wi435FindSegment(t, snapshot, id)
		if segment.State != "checking" || segment.CheckPR == nil {
			t.Fatalf("segment %d after check start = %+v, want checking with check request", id, segment)
		}
	}
	pr2 := *wi435FindSegment(t, snapshot, 2).CheckPR
	pr3 := *wi435FindSegment(t, snapshot, 3).CheckPR
	wi435Submit(t, f, wi435SubmitBodyFor(branch4, head4, head3, "urgent-s4", "engineer/session-d"))

	baseRun := fakegithub.WorkflowRun{
		ID: 7100, Name: "ci", Event: "push", Status: "completed", Conclusion: "failure",
		HeadSHA: base, CheckSuiteID: 7000, RunAttempt: 1, URL: "https://example.test/runs/7100",
	}
	gh.SetChecks(wi435Project, base, fakegithub.CheckRun{
		ID: 9000, Name: "unit", Status: "completed", Conclusion: "failure", CheckSuiteID: 7000, HeadSHA: base,
	})
	gh.SetWorkflowRuns(wi435Project, baseRun)
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	snapshot = wi435Status(t, f)
	if snapshot.Broken == nil {
		t.Fatal("target did not enter breakage after the target head check failed")
	}
	if snapshot.TargetHead != base || snapshot.NextBase != head4 || len(snapshot.Segments) != 4 {
		t.Fatalf("status after breakage = target_head %q next_base %q segments %d", snapshot.TargetHead, snapshot.NextBase, len(snapshot.Segments))
	}
	seg4 := wi435FindSegment(t, snapshot, 4)
	if seg4.State != "accepted" || seg4.CheckPR != nil || seg4.BlockedBy != "breakage" {
		t.Fatalf("normal segment s4 during breakage = %+v, want accepted without check request blocked by breakage", seg4)
	}
	pullHeads := wi435PullHeads(t, f)
	if got := wi435CountString(pullHeads, branch4); got != 0 {
		t.Fatalf("s4 check requests created during breakage = %d, want 0", got)
	}
	for _, branch := range []string{branch1, branch2, branch3} {
		if got := wi435CountString(pullHeads, branch); got != 1 {
			t.Fatalf("check requests for %s = %d, want 1", branch, got)
		}
	}

	events := wi435Events(t, f, 0, 1000).Events
	openedEvents := wi435EventsOfType(events, "target_breakage_opened")
	if len(openedEvents) != 1 {
		t.Fatalf("target_breakage_opened events = %d, want 1", len(openedEvents))
	}
	opened := openedEvents[0]
	if opened.Target != wi435Target || opened.SegmentID != 0 || opened.SchemaVersion != 1 {
		t.Fatalf("breakage opened event = %+v", opened)
	}
	if opened.Since.IsZero() {
		t.Fatal("breakage opened since is zero, want timestamp")
	}
	if len(opened.Failing) != 1 || opened.Failing[0].Check != "unit" || opened.Failing[0].Conclusion == nil || *opened.Failing[0].Conclusion != "failure" {
		t.Fatalf("breakage opened failing = %+v, want unit failure", opened.Failing)
	}
	openedSince := opened.Since

	beforeReject := wi435Status(t, f)
	beforeRejectCursor := f.EventCursor(wi435Project, wi435Target)
	res := wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", wi435SubmitBodyFor(branch5, head5, head4, "rejected-normal", "engineer/session-e"))
	rejected := wi435RequireProblem(t, res, apperr.InvalidState)
	if rejected["title"] != "target is broken" {
		t.Fatalf("normal submit during breakage = %v, want broken target refusal", rejected)
	}
	afterReject := wi435Status(t, f)
	if f.EventCursor(wi435Project, wi435Target) != beforeRejectCursor || len(afterReject.Segments) != 4 {
		t.Fatalf("normal rejection changed state: before=%+v after=%+v", beforeReject, afterReject)
	}

	beforeInsert := wi435Status(t, f)
	beforeInsertCursor := f.EventCursor(wi435Project, wi435Target)
	res = wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", wi435SubmitBody{
		Target: wi435Target, Branch: branch5, Head: head5, Base: head5, Mode: "urgent",
		Reason: "wrong insert point", Tag: "bad-urgent", RequestedBy: "engineer/session-urgent",
	})
	badInsert := wi435RequireProblem(t, res, apperr.Conflict)
	if badInsert["title"] != "base is not an insert point" || badInsert["detail"] != "urgent base must be the target head or the head of an open segment" {
		t.Fatalf("invalid insert point problem = %v", badInsert)
	}
	if got := wi435DocString(t, badInsert, "next_base"); got != head4 {
		t.Fatalf("invalid insert point next_base = %v, want %s", got, head4)
	}
	wantInsertPoints := []string{base, head1, head2, head3, head4}
	if got := wi435DocStringList(t, badInsert, "insert_points"); !slices.Equal(got, wantInsertPoints) {
		t.Fatalf("insert_points = %v, want %v", got, wantInsertPoints)
	}
	if afterBad := wi435Status(t, f); f.EventCursor(wi435Project, wi435Target) != beforeInsertCursor || len(afterBad.Segments) != 4 {
		t.Fatalf("invalid urgent submit changed state: before=%+v after=%+v", beforeInsert, afterBad)
	}

	fixSession := wi435NewSession(t, f, "urgent-fix-session")
	fixBranch := "train/main/urgent-fix"
	fixSession.resetBranch(fixBranch, head1)
	fixHead := fixSession.commit(fixBranch, map[string]string{"urgent/fix.txt": "repair\n"})
	fixSession.push(fixBranch)
	gh.SetChecks(wi435Project, fixHead, fakegithub.CheckRun{
		ID: 9004, Name: "unit", Status: "in_progress", CheckSuiteID: 7004, HeadSHA: fixHead,
	})

	const urgentReason = "urgent fix for broken target"
	beforeInsertCursor = f.EventCursor(wi435Project, wi435Target)
	inserted := wi435Submit(t, f, wi435SubmitBody{
		Target: wi435Target, Branch: fixBranch, Head: fixHead, Base: head1, Tag: "urgent-fix",
		RequestedBy: "engineer/session-urgent", Mode: "urgent", Reason: urgentReason,
	})
	if inserted.SegmentID != 5 || inserted.State != "accepted" || inserted.Position != 2 || !slices.Equal(inserted.VoidedSegments, []int64{2, 3, 4}) {
		t.Fatalf("urgent submit response = %+v, want segment 5 accepted at position 2 voiding 2,3,4", inserted)
	}
	afterInsertCursor := f.EventCursor(wi435Project, wi435Target)
	if afterInsertCursor <= beforeInsertCursor {
		t.Fatalf("urgent submit cursor = %d, want greater than %d", afterInsertCursor, beforeInsertCursor)
	}

	insertPage := wi435Events(t, f, beforeInsertCursor, 1000)
	if insertPage.HasMore || insertPage.NextCursor != afterInsertCursor || len(insertPage.Events) != 4 {
		t.Fatalf("urgent insert events: len=%d next_cursor=%d has_more=%v, want 4 events ending at %d", len(insertPage.Events), insertPage.NextCursor, insertPage.HasMore, afterInsertCursor)
	}
	wantVoided := []int64{2, 3, 4}
	wantVoidBranches := []string{branch2, branch3, branch4}
	wantVoidHeads := []string{head2, head3, head4}
	for i := range wantVoided {
		event := insertPage.Events[i]
		if event.Type != "segment_voided" || event.Target != wi435Target || event.SchemaVersion != 1 || event.SegmentID != wantVoided[i] {
			t.Fatalf("insert event %d = %+v, want segment_voided for %d", i, event, wantVoided[i])
		}
		if event.Reason != "urgent_insert" || event.ReasonDetail != urgentReason || event.By != "engineer/session-urgent" ||
			event.NextBase != fixHead || event.Branch != wantVoidBranches[i] || event.Head != wantVoidHeads[i] {
			t.Fatalf("segment_voided %d = %+v, want urgent_insert fields", i, event)
		}
	}
	acceptedEvent := insertPage.Events[3]
	if acceptedEvent.Type != "segment_accepted" || acceptedEvent.SegmentID != 5 || acceptedEvent.SchemaVersion != 1 {
		t.Fatalf("urgent accepted event = %+v", acceptedEvent)
	}
	if acceptedEvent.Kind != "urgent" || acceptedEvent.Branch != fixBranch || acceptedEvent.Base != head1 || acceptedEvent.Head != fixHead ||
		acceptedEvent.Reason != urgentReason || acceptedEvent.RequestedBy != "engineer/session-urgent" ||
		acceptedEvent.Tag != "urgent-fix" || !slices.Equal(acceptedEvent.VoidedSegments, wantVoided) {
		t.Fatalf("urgent accepted event = %+v, want urgent insert fields", acceptedEvent)
	}
	for _, id := range []int{2, 3, 4} {
		wi435RequireSegmentState(t, f, int64(id), "voided")
	}
	wi435RequireSegmentState(t, f, 1, "failed")

	wi435Sync(t, f)
	wi435WaitActions(t, f)
	pullStates := wi435FakePullStates(f)
	for _, pr := range []int{pr2, pr3} {
		if pullStates[pr] != "closed" {
			t.Fatalf("voided check request pull %d state = %q, want closed", pr, pullStates[pr])
		}
		if count := wi435PullCloseRequested(f, pr); !count {
			t.Fatalf("close request for voided check request pull %d missing", pr)
		}
	}
	if counts := wi435ActionStatusCounts(t, f); counts["close_check_request:done"] != 2 {
		t.Fatalf("urgent insert close_check_request actions done = %d, want 2; actions=%v", counts["close_check_request:done"], counts)
	}
	snapshot = wi435Status(t, f)
	if snapshot.Broken == nil || snapshot.TargetHead != base || len(snapshot.Segments) != 2 {
		t.Fatalf("status after urgent check start = broken=%+v target_head=%q next_base=%q segments=%d", snapshot.Broken, snapshot.TargetHead, snapshot.NextBase, len(snapshot.Segments))
	}
	urgentSegmentStatus := wi435FindSegment(t, snapshot, 5)
	if urgentSegmentStatus.State != "checking" || urgentSegmentStatus.CheckPR == nil {
		t.Fatalf("urgent segment after start = %+v, want checking with check request", urgentSegmentStatus)
	}
	if got := wi435CountString(wi435PullHeads(t, f), fixBranch); got != 1 {
		t.Fatalf("urgent check requests for %s = %d, want 1", fixBranch, got)
	}

	accepted := wi435Accept(t, f, 1, "accepted to unblock urgent landing", "operator")
	if accepted.State != "passed" {
		t.Fatalf("accept s1 response = %+v, want passed", accepted)
	}
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	snapshot = wi435Status(t, f)
	if snapshot.Broken == nil || snapshot.TargetHead != head1 || snapshot.NextBase != fixHead || len(snapshot.Segments) != 1 {
		t.Fatalf("status after s1 landing = broken=%+v target_head=%q next_base=%q segments=%d", snapshot.Broken, snapshot.TargetHead, snapshot.NextBase, len(snapshot.Segments))
	}
	if remaining := wi435FindSegment(t, snapshot, 5); remaining.State != "checking" {
		t.Fatalf("urgent segment after s1 landing = %+v, want checking", remaining)
	}
	wi435RequireSegmentState(t, f, 1, "landed")
	patches := wi435MainPatches(t, f)
	if len(patches) != 1 || patches[0].SHA != head1 || patches[0].Force || patches[0].Status != http.StatusOK {
		t.Fatalf("landing PATCHes after s1 = %+v, want one fast-forward to %s", patches, head1)
	}
	events = wi435Events(t, f, 0, 1000).Events
	if len(wi435EventsOfType(events, "target_breakage_closed")) != 0 {
		t.Fatal("breakage closed before the repair landed")
	}
	landedEvents := wi435EventsOfType(events, "segment_landed")
	if len(landedEvents) != 1 || landedEvents[0].SegmentID != 1 {
		t.Fatalf("landed events after s1 landing = %+v, want only segment 1", landedEvents)
	}

	fixRun := fakegithub.WorkflowRun{
		ID: 7104, Name: "ci", Event: "push", Status: "completed", Conclusion: "success",
		HeadSHA: fixHead, CheckSuiteID: 7004, RunAttempt: 1, URL: "https://example.test/runs/7104",
	}
	gh.SetChecks(wi435Project, fixHead, fakegithub.CheckRun{
		ID: 9004, Name: "unit", Status: "completed", Conclusion: "success", CheckSuiteID: 7004, HeadSHA: fixHead,
	})
	gh.SetWorkflowRuns(wi435Project, baseRun, fixRun)
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	snapshot = wi435Status(t, f)
	if snapshot.Broken != nil || snapshot.TargetHead != fixHead || snapshot.NextBase != fixHead || len(snapshot.Segments) != 0 {
		t.Fatalf("status after repair landing = broken=%+v target_head=%q next_base=%q segments=%d", snapshot.Broken, snapshot.TargetHead, snapshot.NextBase, len(snapshot.Segments))
	}
	wi435RequireSegmentState(t, f, 5, "landed")
	remoteHead, ok := repo.RemoteHead("main")
	if !ok || remoteHead != fixHead {
		t.Fatalf("remote main head = %q (ok=%v), want %s", remoteHead, ok, fixHead)
	}
	patches = wi435MainPatches(t, f)
	if len(patches) != 2 {
		t.Fatalf("landing PATCHes = %+v, want two", patches)
	}
	for i, wantSHA := range []string{head1, fixHead} {
		if patches[i].SHA != wantSHA || patches[i].Force || patches[i].Status != http.StatusOK {
			t.Fatalf("landing PATCH %d = %+v, want fast-forward to %s", i, patches[i], wantSHA)
		}
	}

	events = wi435Events(t, f, 0, 1000).Events
	landedIDs := make([]int64, 0)
	for _, event := range events {
		if event.Type == "segment_landed" {
			landedIDs = append(landedIDs, event.SegmentID)
		}
	}
	if !slices.Equal(landedIDs, []int64{1, 5}) {
		t.Fatalf("segment_landed order = %v, want [1 5]", landedIDs)
	}
	closedEvents := wi435EventsOfType(events, "target_breakage_closed")
	if len(closedEvents) != 1 {
		t.Fatalf("target_breakage_closed events = %d, want 1", len(closedEvents))
	}
	closed := closedEvents[0]
	if closed.Target != wi435Target || closed.SegmentID != 0 {
		t.Fatalf("breakage closed event = %+v", closed)
	}
	if !closed.Since.Equal(openedSince) {
		t.Fatalf("breakage closed since = %q, want opened since %q", closed.Since, openedSince)
	}
	if closed.ClosedAt.IsZero() {
		t.Fatal("breakage closed event has zero closed_at")
	}
	if closed.FixedBy == nil || closed.FixedBy.SegmentID != 5 || closed.FixedBy.Head != fixHead {
		t.Fatalf("breakage closed fixed_by = %+v, want segment 5 head %s", closed.FixedBy, fixHead)
	}
	lastClosedIndex, lastLandedIndex := -1, -1
	for i, event := range events {
		if event.Type == "target_breakage_closed" {
			lastClosedIndex = i
		}
		if event.Type == "segment_landed" && event.SegmentID == 5 {
			lastLandedIndex = i
		}
	}
	if lastLandedIndex < 0 || lastClosedIndex <= lastLandedIndex {
		t.Fatalf("target_breakage_closed index %d not after urgent landing index %d", lastClosedIndex, lastLandedIndex)
	}

	afterBranch := "train/main/urgent-after"
	afterHead := fixSession.commit(afterBranch, map[string]string{"urgent/after.txt": "after\n"})
	fixSession.push(afterBranch)
	gh.SetChecks(wi435Project, afterHead, fakegithub.CheckRun{ID: 9005, Name: "unit", Status: "in_progress"})
	afterSubmit := wi435Submit(t, f, wi435SubmitBodyFor(afterBranch, afterHead, fixHead, "after-breakage", "engineer/session-a"))
	if afterSubmit.SegmentID != 6 || afterSubmit.State != "accepted" || afterSubmit.Position != 1 {
		t.Fatalf("resumed submit response = %+v, want accepted segment 6", afterSubmit)
	}
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	snapshot = wi435Status(t, f)
	if snapshot.Broken != nil || len(snapshot.Segments) != 1 {
		t.Fatalf("status after resumed submit = broken=%+v segments=%d", snapshot.Broken, len(snapshot.Segments))
	}
	if resumedSegment := wi435FindSegment(t, snapshot, 6); resumedSegment.State != "checking" || resumedSegment.CheckPR == nil {
		t.Fatalf("resumed normal segment = %+v, want checking with check request", resumedSegment)
	}
}

func wi435UrgentSegmentCheck(t *testing.T, f *trainFixture, id int64) train.SegmentStatus {
	t.Helper()
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	status := wi435Status(t, f)
	segment := wi435FindSegment(t, status, id)
	if segment.State != "checking" || segment.CheckPR == nil || *segment.CheckPR <= 0 {
		t.Fatalf("segment %d = %+v, want checking with check request", id, segment)
	}
	return segment
}

// TestUrgentInsertAtTargetHeadVoidsOpenQueue checks urgent insertion at target head voids every open segment in order and cleans up their checks and runs.
func TestUrgentInsertAtTargetHeadVoidsOpenQueue(t *testing.T) {
	f := wi435Start(t)
	gh := f.GitHub()
	gh.SetProtection(wi435Project, "main", fakegithub.RequiredCheck{Context: "unit"})
	wi435Sync(t, f)
	repo := f.Repo(wi435Project)
	base, ok := repo.RemoteHead("main")
	if !ok {
		t.Fatal("remote main branch is missing")
	}
	baseline := wi435Status(t, f)
	if baseline.TargetHead != base || baseline.NextBase != base || len(baseline.Segments) != 0 {
		t.Fatalf("baseline status = %+v, want healthy %s with empty queue", baseline, base)
	}

	session := wi435NewSession(t, f, "urgent-head-chain-session")
	branch1 := "train/main/head-s1"
	branch2 := "train/main/head-s2"
	branch3 := "train/main/head-s3"
	head1 := session.commit(branch1, map[string]string{"urgent/head-s1.txt": "s1\n"})
	session.push(branch1)
	head2 := session.commit(branch2, map[string]string{"urgent/head-s2.txt": "s2\n"})
	session.push(branch2)
	head3 := session.commit(branch3, map[string]string{"urgent/head-s3.txt": "s3\n"})
	session.push(branch3)

	first := wi435Submit(t, f, wi435SubmitBodyFor(branch1, head1, base, "head-s1", "engineer/session-a"))
	if first.SegmentID != 1 || first.State != "accepted" || first.Position != 1 {
		t.Fatalf("s1 submit response = %+v, want accepted first segment", first)
	}
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	snapshot := wi435Status(t, f)
	seg1 := wi435FindSegment(t, snapshot, 1)
	if seg1.State != "checking" || seg1.CheckPR == nil {
		t.Fatalf("s1 after check start = %+v, want checking with check request", seg1)
	}
	pr1 := *seg1.CheckPR

	const runID = int64(9601)
	gh.SetChecks(wi435Project, head1, fakegithub.CheckRun{
		ID: 9101, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 9101, HeadSHA: head1,
	})
	gh.SetWorkflowRuns(wi435Project, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: head1,
		CheckSuiteID: 9101, RunAttempt: 1, URL: "https://example.test/runs/9601", PullRequests: []int{pr1},
	})
	gh.SetJobs(wi435Project, runID, fakegithub.Job{
		ID: 9501, RunID: runID, Name: "unit", Status: "in_progress",
		Labels: []string{"ubuntu-latest"}, URL: "https://example.test/jobs/9501",
	})
	wi435Sync(t, f)
	wi435WaitActions(t, f)
	var activeRuns int
	if err := f.DB().QueryRow(`SELECT COUNT(*) FROM train_runs WHERE segment_id = 1 AND ended IS NULL`).Scan(&activeRuns); err != nil {
		t.Fatalf("counting active runs for segment 1: %v", err)
	}
	if activeRuns != 1 {
		t.Fatalf("active runs for segment 1 = %d, want 1", activeRuns)
	}
	if snapshot = wi435Status(t, f); wi435FindSegment(t, snapshot, 1).State != "checking" {
		t.Fatalf("s1 after run observation = %+v, want checking", snapshot)
	}

	second := wi435Submit(t, f, wi435SubmitBodyFor(branch2, head2, head1, "head-s2", "engineer/session-b"))
	if second.SegmentID != 2 || second.State != "accepted" || second.Position != 2 {
		t.Fatalf("s2 submit response = %+v, want accepted second segment", second)
	}
	seg2 := wi435UrgentSegmentCheck(t, f, 2)
	pr2 := *seg2.CheckPR

	third := wi435Submit(t, f, wi435SubmitBodyFor(branch3, head3, head2, "head-s3", "engineer/session-c"))
	if third.SegmentID != 3 || third.State != "accepted" || third.Position != 3 {
		t.Fatalf("s3 submit response = %+v, want accepted third segment", third)
	}
	seg3 := wi435UrgentSegmentCheck(t, f, 3)
	pr3 := *seg3.CheckPR

	urgentSession := wi435NewSession(t, f, "urgent-head-fix-session")
	urgentBranch := "train/main/head-urgent"
	urgentSession.resetBranch(urgentBranch, base)
	urgentHead := urgentSession.commit(urgentBranch, map[string]string{"urgent/head-urgent.txt": "urgent\n"})
	urgentSession.push(urgentBranch)
	const urgentReason = "urgent insert at target head"
	beforeInsertCursor := f.EventCursor(wi435Project, wi435Target)
	inserted := wi435Submit(t, f, wi435SubmitBody{
		Target: wi435Target, Branch: urgentBranch, Head: urgentHead, Base: base, Mode: "urgent",
		Reason: urgentReason, Tag: "head-urgent", RequestedBy: "engineer/session-urgent",
	})
	wantVoided := []int64{1, 2, 3}
	if inserted.SegmentID != 4 || inserted.State != "accepted" || inserted.Position != 1 || !slices.Equal(inserted.VoidedSegments, wantVoided) {
		t.Fatalf("urgent submit response = %+v, want segment 4 accepted at position 1 voiding %v", inserted, wantVoided)
	}
	afterInsertCursor := f.EventCursor(wi435Project, wi435Target)
	if afterInsertCursor <= beforeInsertCursor {
		t.Fatalf("urgent submit cursor = %d, want greater than %d", afterInsertCursor, beforeInsertCursor)
	}
	afterInsert := wi435Status(t, f)
	if afterInsert.TargetHead != base || afterInsert.NextBase != urgentHead || len(afterInsert.Segments) != 1 {
		t.Fatalf("status after urgent insert = target_head %q next_base %q segments %+v, want only urgent segment 4", afterInsert.TargetHead, afterInsert.NextBase, afterInsert.Segments)
	}
	if afterInsert.Segments[0].SegmentID != 4 || (afterInsert.Segments[0].State != "accepted" && afterInsert.Segments[0].State != "checking") {
		t.Fatalf("status after urgent insert segment = %+v, want accepted or checking segment 4", afterInsert.Segments[0])
	}

	insertPage := wi435Events(t, f, beforeInsertCursor, 1000)
	if insertPage.HasMore || insertPage.NextCursor != afterInsertCursor || len(insertPage.Events) != 4 {
		t.Fatalf("urgent insert events: len=%d next_cursor=%d has_more=%v, want 4 events ending at %d", len(insertPage.Events), insertPage.NextCursor, insertPage.HasMore, afterInsertCursor)
	}
	wantBranches := []string{branch1, branch2, branch3}
	wantHeads := []string{head1, head2, head3}
	for i, id := range wantVoided {
		event := insertPage.Events[i]
		if event.Type != "segment_voided" || event.Target != wi435Target || event.SchemaVersion != 1 || event.SegmentID != id {
			t.Fatalf("insert event %d = %+v, want segment_voided for %d", i, event, id)
		}
		if event.Reason != "urgent_insert" || event.ReasonDetail != urgentReason || event.By != "engineer/session-urgent" ||
			event.NextBase != urgentHead || event.Branch != wantBranches[i] || event.Head != wantHeads[i] {
			t.Fatalf("segment_voided %d = %+v, want urgent_insert fields", id, event)
		}
	}
	acceptedEvent := insertPage.Events[3]
	if acceptedEvent.Type != "segment_accepted" || acceptedEvent.SegmentID != 4 || acceptedEvent.SchemaVersion != 1 {
		t.Fatalf("urgent accepted event = %+v", acceptedEvent)
	}
	if acceptedEvent.Kind != "urgent" || acceptedEvent.Base != base || acceptedEvent.Head != urgentHead ||
		acceptedEvent.Reason != urgentReason || acceptedEvent.RequestedBy != "engineer/session-urgent" ||
		acceptedEvent.Tag != "head-urgent" || !slices.Equal(acceptedEvent.VoidedSegments, wantVoided) {
		t.Fatalf("urgent accepted event = %+v, want urgent insert fields", acceptedEvent)
	}
	for _, id := range wantVoided {
		wi435RequireSegmentState(t, f, id, "voided")
	}

	wi435WaitActions(t, f)
	pullStates := wi435FakePullStates(f)
	for _, pr := range []int{pr1, pr2, pr3} {
		if pullStates[pr] != "closed" {
			t.Fatalf("voided check request pull %d state = %q, want closed", pr, pullStates[pr])
		}
		if !wi435PullCloseRequested(f, pr) {
			t.Fatalf("close request for voided check request pull %d missing", pr)
		}
	}
	if count := wi435RequestCount(f, http.MethodPost, fmt.Sprintf("/repos/%s/actions/runs/%d/cancel", wi435Project, runID)); count != 1 {
		t.Fatalf("cancel_run requests for run %d = %d, want 1", runID, count)
	}
	if info := wi435FakeRunInfo(t, f, runID); info.Status != "completed" || info.Conclusion != "cancelled" {
		t.Fatalf("fake run %d after urgent void = %+v, want completed cancelled", runID, info)
	}
	actionCounts := wi435ActionStatusCounts(t, f)
	if actionCounts["close_check_request:done"] != 3 {
		t.Fatalf("close_check_request actions done = %d, want 3; actions=%v", actionCounts["close_check_request:done"], actionCounts)
	}
	if actionCounts["cancel_run:done"] != 1 {
		t.Fatalf("cancel_run actions done = %d, want 1; actions=%v", actionCounts["cancel_run:done"], actionCounts)
	}

	wi435Sync(t, f)
	wi435WaitActions(t, f)
	snapshot = wi435Status(t, f)
	if snapshot.TargetHead != base || snapshot.NextBase != urgentHead || len(snapshot.Segments) != 1 {
		t.Fatalf("status after urgent check start = target_head %q next_base %q segments=%+v, want only urgent segment 4", snapshot.TargetHead, snapshot.NextBase, snapshot.Segments)
	}
	urgentStatus := wi435FindSegment(t, snapshot, 4)
	if urgentStatus.State != "checking" || urgentStatus.CheckPR == nil {
		t.Fatalf("urgent segment after check start = %+v, want checking with check request", urgentStatus)
	}
}
