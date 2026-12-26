package l1train

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/train"
)

func submitWindowClaimL1(t *testing.T, session *testkit.FakeSession, target string, body map[string]any) train.ClaimResponse {
	t.Helper()
	result := session.CallRaw("train.claim", map[string]any{"target": target, "body": body})
	if result.Err != nil || result.Status != http.StatusOK {
		t.Fatalf("train.claim through session: status %d code %q err %v body %s",
			result.Status, result.Code, result.Err, strings.TrimSpace(string(result.Body)))
	}
	var response train.ClaimResponse
	if err := json.Unmarshal(result.Body, &response); err != nil {
		t.Fatalf("decoding train.claim response %s: %v", strings.TrimSpace(string(result.Body)), err)
	}
	return response
}

// TestSubmitWindowExpiresOnTick checks a held submit window with one of two
// segments submitted expires on a real tick after the timeout, hands over to
// the waiting session, and the later session can submit while the expired
// holder is rejected as not holding it.
func TestSubmitWindowExpiresOnTick(t *testing.T) {
	const (
		project = "example/submit-window-expiry"
		timeout = 5 * time.Minute
	)
	f := NewFixture(t,
		WithProject(project),
		WithTrainConfig(func(c *train.Config) {
			c.SubmitWindowTimeout = timeout
			c.TrainCapacity = 2
		}),
	).Start()
	f.MustSync()
	base := f.TargetHead()
	start := f.Clock().Now()

	engineerA := f.Session
	engineerB := f.Harness.Session(f.Name, "engineer-b")
	t.Cleanup(engineerB.Exit)

	claimA := submitWindowClaimL1(t, engineerA, f.Target, map[string]any{
		"tag": "window-a", "requested_by": "engineer-a", "segments": 2,
	})
	if claimA.WindowID <= 0 || claimA.State != "held" || claimA.Segments != 2 {
		t.Fatalf("A claim = %+v, want held window with segments 2", claimA)
	}
	wantAExpires := start.Add(timeout)
	if claimA.ExpiresAt == nil || !claimA.ExpiresAt.Equal(wantAExpires) {
		t.Fatalf("A claim expires_at = %v, want %v", claimA.ExpiresAt, wantAExpires)
	}
	claimB := submitWindowClaimL1(t, engineerB, f.Target, map[string]any{
		"tag": "window-b", "requested_by": "engineer-b", "segments": 2,
	})
	if claimB.WindowID <= 0 || claimB.State != "waiting" || claimB.Position != 1 || claimB.Segments != 2 {
		t.Fatalf("B claim = %+v, want waiting window at position 1 with segments 2", claimB)
	}
	if claimB.Holder == nil || claimB.Holder.Tag != "window-a" || claimB.Holder.RequestedBy != "engineer-a" ||
		!claimB.Holder.ExpiresAt.Equal(wantAExpires) {
		t.Fatalf("B claim holder = %+v, want engineer-a window-a expiring at %v", claimB.Holder, wantAExpires)
	}

	branchA := "train/main/window-a"
	headA, baseA := f.CreateSegmentBranch(branchA, map[string]string{"window-a.txt": "a\n"})
	if baseA != base {
		t.Fatalf("A branch base = %q, want target head %q", baseA, base)
	}
	firstA := engineerA.CallRaw("train.submit", map[string]any{"body": map[string]any{
		"target": f.Target, "branch": branchA, "head": headA, "base": baseA,
		"tag": "window-a", "requested_by": "engineer-a",
	}})
	if firstA.Err != nil || firstA.Status != http.StatusOK {
		t.Fatalf("A first train.submit: status %d code %q err %v body %s",
			firstA.Status, firstA.Code, firstA.Err, strings.TrimSpace(string(firstA.Body)))
	}
	var submitA train.SubmitResponse
	if err := json.Unmarshal(firstA.Body, &submitA); err != nil {
		t.Fatalf("decoding A train.submit response %s: %v", strings.TrimSpace(string(firstA.Body)), err)
	}
	if submitA.SegmentID <= 0 || submitA.State != "accepted" {
		t.Fatalf("A first train.submit response = %+v, want accepted segment", submitA)
	}
	statusAfterA := f.MustStatus()
	if sh := statusAfterA.SubmitWindow; sh == nil || sh.Holder == nil || sh.Holder.Tag != "window-a" || sh.Holder.Submitted != 1 {
		t.Fatalf("holder after first segment = %+v, want window-a held with submitted 1", statusAfterA.SubmitWindow)
	}

	f.Clock().Advance(timeout + time.Minute)
	tickAt := start.Add(timeout + time.Minute)
	f.MustTick()

	status := f.MustStatus()
	if status.SubmitWindow == nil || status.SubmitWindow.Holder == nil {
		t.Fatalf("train.status submit_window = %+v, want engineer-b holding the window", status.SubmitWindow)
	}
	holder := status.SubmitWindow.Holder
	if holder.Tag != "window-b" || holder.RequestedBy != "engineer-b" || holder.Segments != 2 || holder.Submitted != 0 {
		t.Fatalf("holder after expiry = %+v, want engineer-b window-b with segments 2 and submitted 0", *holder)
	}
	wantBExpires := tickAt.Add(timeout)
	if !holder.GrantedAt.Equal(tickAt) || !holder.ExpiresAt.Equal(wantBExpires) {
		t.Errorf("holder times = granted_at %v expires_at %v, want %v/%v",
			holder.GrantedAt, holder.ExpiresAt, tickAt, wantBExpires)
	}
	if len(status.SubmitWindow.Waiting) != 0 {
		t.Errorf("waiting windows = %+v, want none", status.SubmitWindow.Waiting)
	}

	events := f.MustEvents("0")
	endedIndex, grantedIndex := -1, -1
	for i := range events.Events {
		ev := events.Events[i]
		if ev.Type == "submit_window_ended" && ev.WindowID == claimA.WindowID {
			endedIndex = i
		}
		if ev.Type == "submit_window_granted" && ev.WindowID == claimB.WindowID {
			grantedIndex = i
		}
	}
	if endedIndex < 0 {
		t.Fatalf("events lack submit_window_ended for window %d: %+v", claimA.WindowID, events.Events)
	}
	if grantedIndex < 0 {
		t.Fatalf("events lack submit_window_granted for window %d: %+v", claimB.WindowID, events.Events)
	}
	endedEvent := events.Events[endedIndex]
	if endedEvent.Tag != "window-a" || endedEvent.RequestedBy != "engineer-a" || endedEvent.EndReason != "expired" ||
		endedEvent.Segments != 2 || endedEvent.Submitted != 1 || endedEvent.SubmittedSegmentID == nil || *endedEvent.SubmittedSegmentID != submitA.SegmentID {
		t.Errorf("expired event = %+v, want window-a expired with segments 2 and submitted 1 segment %d", endedEvent, submitA.SegmentID)
	}
	if !endedEvent.At.Equal(tickAt) {
		t.Errorf("expired event at = %v, want %v", endedEvent.At, tickAt)
	}
	grantedEvent := events.Events[grantedIndex]
	if grantedEvent.Tag != "window-b" || grantedEvent.RequestedBy != "engineer-b" || !grantedEvent.Queued ||
		grantedEvent.NextBase != headA {
		t.Errorf("granted event = %+v, want queued grant for window-b next_base %q", grantedEvent, headA)
	}
	if !grantedEvent.At.Equal(tickAt) || !grantedEvent.ExpiresAt.Equal(wantBExpires) {
		t.Errorf("granted event times = at %v expires_at %v, want %v/%v",
			grantedEvent.At, grantedEvent.ExpiresAt, tickAt, wantBExpires)
	}

	branchB := "train/main/window-b"
	if status.NextBase != headA {
		t.Fatalf("next_base after A segment = %q, want %q", status.NextBase, headA)
	}
	baseB := status.NextBase
	clone := f.Repo.Path()
	if _, err := f.Repo.Git(clone, "checkout", "-q", "-B", branchB, baseB); err != nil {
		t.Fatalf("creating B branch: %v", err)
	}
	headB := f.Repo.Commit(clone, map[string]string{"window-b.txt": "b\n"})
	f.Repo.Push(clone, branchB)
	if got, ok := f.Repo.RemoteHead(branchB); !ok || got != headB {
		t.Fatalf("remote branch %q = %q, %v, want pushed head %s", branchB, got, ok, headB)
	}
	resultB := engineerB.CallRaw("train.submit", map[string]any{"body": map[string]any{
		"target": f.Target, "branch": branchB, "head": headB, "base": baseB,
		"tag": "window-b", "requested_by": "engineer-b",
	}})
	if resultB.Err != nil || resultB.Status != http.StatusOK {
		t.Fatalf("B train.submit: status %d code %q err %v body %s",
			resultB.Status, resultB.Code, resultB.Err, strings.TrimSpace(string(resultB.Body)))
	}
	var submitB train.SubmitResponse
	if err := json.Unmarshal(resultB.Body, &submitB); err != nil {
		t.Fatalf("decoding B train.submit response %s: %v", strings.TrimSpace(string(resultB.Body)), err)
	}
	if submitB.SegmentID <= 0 || submitB.State != "accepted" {
		t.Fatalf("B train.submit response = %+v, want accepted segment", submitB)
	}

	branchA2 := "train/main/window-a-second"
	headA2, baseA2 := f.CreateSegmentBranch(branchA2, map[string]string{"window-a2.txt": "a2\n"})
	resultA := engineerA.CallRaw("train.submit", map[string]any{"body": map[string]any{
		"target": f.Target, "branch": branchA2, "head": headA2, "base": baseA2,
		"tag": "window-a", "requested_by": "engineer-a",
	}})
	if resultA.Err != nil {
		t.Fatalf("A train.submit failed: %v", resultA.Err)
	}
	document, ok := apperr.DecodeDocument(resultA.Body)
	if resultA.Status != http.StatusConflict || resultA.Code != string(apperr.Conflict) || !ok ||
		document.Status != http.StatusConflict || document.Title != "submit window is held" {
		t.Fatalf("A train.submit = status %d code %q document %+v (ok=%v) body %s, want 409 conflict submit window is held",
			resultA.Status, resultA.Code, document, ok, strings.TrimSpace(string(resultA.Body)))
	}
}
