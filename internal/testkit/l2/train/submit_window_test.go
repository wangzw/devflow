package train

import (
	"net/http"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

func submitWindowClaim(t *testing.T, session *testkit.FakeSession, target string, body map[string]any) trainsvc.ClaimResponse {
	t.Helper()
	result := session.CallRaw("train.claim", map[string]any{"target": target, "body": body})
	return trainL2DecodeResult[trainsvc.ClaimResponse](t, result, "MCP train.claim")
}

func submitWindowRelease(t *testing.T, session *testkit.FakeSession, target string) trainsvc.ReleaseResponse {
	t.Helper()
	result := session.CallRaw("train.release", map[string]any{"target": target})
	return trainL2DecodeResult[trainsvc.ReleaseResponse](t, result, "MCP train.release")
}

// TestSubmitWindowClaimReleaseL2 checks claiming a submit window, queuing,
// the train.status submit_window snapshot, handover on release and the
// no-session-key rejection of an HTTP claim without a session.
func TestSubmitWindowClaimReleaseL2(t *testing.T) {
	f := startTrainFixture(t)
	base := f.PrepareTarget(f.Project, f.Target)
	engineerA := f.RegisterSession(f.Project, "engineer-a")
	engineerB := f.RegisterSession(f.Project, "engineer-b")

	claimA := submitWindowClaim(t, engineerA, f.Target, map[string]any{
		"tag": "window-a", "requested_by": "engineer-a", "segments": 2,
	})
	if claimA.WindowID <= 0 || claimA.State != "held" || claimA.Segments != 2 || claimA.Position != 0 || claimA.Holder != nil {
		t.Fatalf("claim A = %+v, want held window with segments 2 and position 0", claimA)
	}
	if claimA.NextBase == nil || *claimA.NextBase != base {
		t.Fatalf("claim A next_base = %v, want %q", claimA.NextBase, base)
	}
	if claimA.ExpiresAt == nil || claimA.ExpiresAt.Location() != time.UTC {
		t.Fatalf("claim A expires_at = %v, want UTC time", claimA.ExpiresAt)
	}

	claimB := submitWindowClaim(t, engineerB, f.Target, map[string]any{
		"tag": "window-b", "requested_by": "engineer-b",
	})
	if claimB.WindowID <= 0 || claimB.WindowID == claimA.WindowID || claimB.State != "waiting" ||
		claimB.Segments != 1 || claimB.Position != 1 {
		t.Fatalf("claim B = %+v, want waiting window with position 1 and segments 1", claimB)
	}
	if claimB.NextBase != nil || claimB.ExpiresAt != nil {
		t.Fatalf("claim B next_base=%v expires_at=%v, want both null", claimB.NextBase, claimB.ExpiresAt)
	}
	if claimB.Holder == nil || claimB.Holder.Tag != "window-a" || claimB.Holder.RequestedBy != "engineer-a" ||
		!claimB.Holder.ExpiresAt.Equal(*claimA.ExpiresAt) {
		t.Fatalf("claim B holder = %+v, want engineer-a window-a expiring at %v", claimB.Holder, *claimA.ExpiresAt)
	}

	statusResult := engineerA.Call("train.status", map[string]any{"target": f.Target})
	status := trainL2DecodeResult[trainsvc.StatusResponse](t, statusResult, "MCP train.status")
	if status.SubmitWindow == nil || status.SubmitWindow.Holder == nil {
		t.Fatalf("train.status submit_window = %+v, want a held window and one waiter", status.SubmitWindow)
	}
	holder := status.SubmitWindow.Holder
	if holder.Tag != "window-a" || holder.RequestedBy != "engineer-a" || holder.Segments != 2 || holder.Submitted != 0 {
		t.Fatalf("train.status holder = %+v, want engineer-a window-a with segments 2 and submitted 0", *holder)
	}
	if holder.GrantedAt.Location() != time.UTC || !holder.GrantedAt.Before(holder.ExpiresAt) ||
		!holder.ExpiresAt.Equal(*claimA.ExpiresAt) {
		t.Fatalf("train.status holder times = granted_at %v expires_at %v, want UTC times ending at %v",
			holder.GrantedAt, holder.ExpiresAt, *claimA.ExpiresAt)
	}
	if len(status.SubmitWindow.Waiting) != 1 {
		t.Fatalf("train.status waiting = %+v, want engineer-b only", status.SubmitWindow.Waiting)
	}
	waiter := status.SubmitWindow.Waiting[0]
	if waiter.Tag != "window-b" || waiter.RequestedBy != "engineer-b" || waiter.ClaimedAt.Location() != time.UTC {
		t.Fatalf("train.status waiter = %+v, want engineer-b window-b with UTC claimed_at", waiter)
	}

	releaseA := submitWindowRelease(t, engineerA, f.Target)
	if releaseA.WindowID != claimA.WindowID || releaseA.State != "ended" || releaseA.EndReason != "released" {
		t.Fatalf("release A = %+v, want ended released window %d", releaseA, claimA.WindowID)
	}

	claimB2 := submitWindowClaim(t, engineerB, f.Target, map[string]any{
		"tag": "window-b", "requested_by": "engineer-b",
	})
	if claimB2.WindowID != claimB.WindowID || claimB2.State != "held" || claimB2.Segments != 1 ||
		claimB2.Position != 0 || claimB2.Holder != nil {
		t.Fatalf("claim B after release = %+v, want held window %d", claimB2, claimB.WindowID)
	}
	if claimB2.NextBase == nil || *claimB2.NextBase != base {
		t.Fatalf("claim B after release next_base = %v, want %q", claimB2.NextBase, base)
	}
	if claimB2.ExpiresAt == nil || claimB2.ExpiresAt.Location() != time.UTC {
		t.Fatalf("claim B after release expires_at = %v, want UTC time", claimB2.ExpiresAt)
	}

	response := f.HTTPFor(f.Project).Post(trainL2TargetPath(f.Target, "/claim"), map[string]any{
		"tag": "no-session", "requested_by": "no-session",
	})
	response.RequireAppError(t, http.StatusUnauthorized, apperr.NoSessionKey)
}

func submitWindowPushBranchFrom(t *testing.T, f *trainL2Fixture, branch, base string, files map[string]string) string {
	t.Helper()
	p := f.ProjectState(f.Project)
	clone := p.Repo.Path()
	if _, err := p.Repo.Git(clone, "checkout", "-q", "-b", branch, base); err != nil {
		t.Fatalf("train l2: creating branch %q from %s in project %q: %v", branch, base, f.Project, err)
	}
	head := p.Repo.Commit(clone, files)
	p.Repo.Push(clone, branch)
	if got, ok := p.Repo.RemoteHead(branch); !ok || got != head {
		t.Fatalf("train l2: project %q remote branch %q = %q, %v, want pushed head %s", f.Project, branch, got, ok, head)
	}
	return head
}

func submitWindowAssertHeldProblemDocument(t *testing.T, document apperr.Document, holder trainsvc.SubmitWindowHolder, nextBase string) {
	t.Helper()
	if document.Title != "submit window is held" {
		t.Errorf("problem title = %q, want submit window is held", document.Title)
	}
	if document.Detail != "another session holds the submit window for this target; claim the window and submit when it is granted" {
		t.Errorf("problem detail = %q", document.Detail)
	}
	rawHolder, ok := document.Ext["window_holder"]
	if !ok {
		t.Fatalf("problem document lacks window_holder: %+v", document.Ext)
	}
	windowHolder, ok := rawHolder.(map[string]any)
	if !ok {
		t.Fatalf("problem document window_holder = %#v, want object", rawHolder)
	}
	if tag, _ := windowHolder["tag"].(string); tag != holder.Tag {
		t.Errorf("window_holder tag = %q, want %q", tag, holder.Tag)
	}
	if requestedBy, _ := windowHolder["requested_by"].(string); requestedBy != holder.RequestedBy {
		t.Errorf("window_holder requested_by = %q, want %q", requestedBy, holder.RequestedBy)
	}
	expiresRaw, ok := windowHolder["expires_at"].(string)
	if !ok {
		t.Fatalf("window_holder expires_at = %#v, want RFC3339 time string", windowHolder["expires_at"])
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, expiresRaw)
	if err != nil {
		t.Fatalf("parsing window_holder expires_at %q: %v", expiresRaw, err)
	}
	if !expiresAt.Equal(holder.ExpiresAt) {
		t.Errorf("window_holder expires_at = %v, want %v", expiresAt, holder.ExpiresAt)
	}
	if gotBase, _ := document.Ext["next_base"].(string); gotBase != nextBase {
		t.Errorf("problem next_base = %q, want %q", gotBase, nextBase)
	}
}

// TestSubmitWindowSubmitL2 checks normal submits over MCP and HTTP against a
// held submit window: another session is rejected with window_holder and
// next_base, the holder's accepted segments count up to the requested total,
// and the last segment hands the window to the waiting session.
func TestSubmitWindowSubmitL2(t *testing.T) {
	f := startTrainFixture(t)
	base := f.PrepareTarget(f.Project, f.Target)
	engineerA := f.RegisterSession(f.Project, "engineer-a")
	engineerB := f.RegisterSession(f.Project, "engineer-b")

	const (
		branchA1 = "train/main/window-a-1"
		branchA2 = "train/main/window-a-2"
		branchB  = "train/main/window-b-1"
	)
	headA1, segmentBase := f.CreateSegmentBranch(f.Project, f.Target, branchA1, map[string]string{"window-a1.txt": "one\n"})
	if segmentBase != base {
		t.Fatalf("first segment base = %q, want %q", segmentBase, base)
	}
	headA2 := submitWindowPushBranchFrom(t, f, branchA2, headA1, map[string]string{"window-a2.txt": "two\n"})
	headB := submitWindowPushBranchFrom(t, f, branchB, headA2, map[string]string{"window-b.txt": "three\n"})

	claimA := submitWindowClaim(t, engineerA, f.Target, map[string]any{
		"tag": "window-a", "requested_by": "engineer-a", "segments": 2,
	})
	if claimA.WindowID <= 0 || claimA.State != "held" || claimA.Segments != 2 || claimA.Position != 0 || claimA.Holder != nil {
		t.Fatalf("claim A = %+v, want held window with segments 2 and position 0", claimA)
	}
	if claimA.NextBase == nil || *claimA.NextBase != base {
		t.Fatalf("claim A next_base = %v, want %q", claimA.NextBase, base)
	}
	if claimA.ExpiresAt == nil || claimA.ExpiresAt.Location() != time.UTC {
		t.Fatalf("claim A expires_at = %v, want UTC time", claimA.ExpiresAt)
	}
	holderA := trainsvc.SubmitWindowHolder{Tag: "window-a", RequestedBy: "engineer-a", ExpiresAt: *claimA.ExpiresAt}

	claimB := submitWindowClaim(t, engineerB, f.Target, map[string]any{
		"tag": "window-b", "requested_by": "engineer-b",
	})
	if claimB.WindowID <= 0 || claimB.WindowID == claimA.WindowID || claimB.State != "waiting" ||
		claimB.Segments != 1 || claimB.Position != 1 {
		t.Fatalf("claim B = %+v, want waiting window with position 1 and segments 1", claimB)
	}
	if claimB.NextBase != nil || claimB.ExpiresAt != nil {
		t.Fatalf("claim B next_base=%v expires_at=%v, want both null", claimB.NextBase, claimB.ExpiresAt)
	}
	if claimB.Holder == nil || claimB.Holder.Tag != holderA.Tag || claimB.Holder.RequestedBy != holderA.RequestedBy ||
		!claimB.Holder.ExpiresAt.Equal(holderA.ExpiresAt) {
		t.Fatalf("claim B holder = %+v, want %+v", claimB.Holder, holderA)
	}

	rejectedBody := map[string]any{
		"target": f.Target, "branch": branchB, "head": headB, "base": base,
		"tag": "window-b-submit", "requested_by": "engineer-b",
	}
	mcpResult := engineerB.CallRaw("train.submit", map[string]any{"body": rejectedBody})
	mcpDocument := trainL2ResultAppError(t, mcpResult, "MCP train.submit while window held", http.StatusConflict, apperr.Conflict)
	submitWindowAssertHeldProblemDocument(t, mcpDocument, holderA, base)

	httpResponse := f.HTTPFor(f.Project).Post("/api/v1/trains/submit", rejectedBody, trainL2WithSessionKey(engineerB.Key()))
	httpDocument := httpResponse.RequireAppError(t, http.StatusConflict, apperr.Conflict)
	submitWindowAssertHeldProblemDocument(t, httpDocument, holderA, base)
	if got, want := string(mcpResult.Body), string(httpResponse.Body); got != want {
		t.Errorf("MCP problem document = %s, want HTTP problem document %s", got, want)
	}

	firstResult := engineerA.CallRaw("train.submit", map[string]any{"body": map[string]any{
		"target": f.Target, "branch": branchA1, "head": headA1, "base": base,
		"tag": "window-a-first", "requested_by": "engineer-a",
	}})
	first := trainL2DecodeResult[trainsvc.SubmitResponse](t, firstResult, "MCP train.submit first segment")
	if first.SegmentID <= 0 || first.State != "accepted" || first.Position != 1 {
		t.Fatalf("first segment submit = %+v, want accepted at position 1", first)
	}
	f.H.WaitTrainIdle()

	status := f.Status(f.Project, f.Target)
	if status.SubmitWindow == nil || status.SubmitWindow.Holder == nil {
		t.Fatalf("train.status submit_window = %+v, want a held window", status.SubmitWindow)
	}
	holder := status.SubmitWindow.Holder
	if holder.Tag != holderA.Tag || holder.RequestedBy != holderA.RequestedBy || holder.Segments != 2 || holder.Submitted != 1 {
		t.Fatalf("train.status holder after first segment = %+v, want engineer-a window-a with segments 2 and submitted 1", *holder)
	}
	if !holder.ExpiresAt.Equal(holderA.ExpiresAt) {
		t.Errorf("train.status holder expires_at after first segment = %v, want %v", holder.ExpiresAt, holderA.ExpiresAt)
	}
	if len(status.SubmitWindow.Waiting) != 1 || status.SubmitWindow.Waiting[0].Tag != "window-b" {
		t.Errorf("train.status waiting after first segment = %+v, want engineer-b window-b", status.SubmitWindow.Waiting)
	}

	f.H.Clock().Advance(time.Minute)
	handoverAt := f.H.Clock().Now()
	secondResult := engineerA.CallRaw("train.submit", map[string]any{"body": map[string]any{
		"target": f.Target, "branch": branchA2, "head": headA2, "base": headA1,
		"tag": "window-a-second", "requested_by": "engineer-a",
	}})
	second := trainL2DecodeResult[trainsvc.SubmitResponse](t, secondResult, "MCP train.submit second segment")
	if second.SegmentID <= 0 || second.State != "accepted" || second.Position != 2 {
		t.Fatalf("second segment submit = %+v, want accepted at position 2", second)
	}
	f.H.WaitTrainIdle()

	status = f.Status(f.Project, f.Target)
	if status.SubmitWindow == nil || status.SubmitWindow.Holder == nil {
		t.Fatalf("train.status submit_window after second segment = %+v, want B holding the window", status.SubmitWindow)
	}
	nextHolder := status.SubmitWindow.Holder
	if nextHolder.Tag != "window-b" || nextHolder.RequestedBy != "engineer-b" || nextHolder.Segments != 1 || nextHolder.Submitted != 0 {
		t.Fatalf("train.status holder after second segment = %+v, want engineer-b window-b with segments 1 and submitted 0", *nextHolder)
	}
	windowTimeout := holder.ExpiresAt.Sub(holder.GrantedAt)
	if !nextHolder.GrantedAt.Equal(handoverAt) {
		t.Errorf("train.status holder granted_at = %v, want %v", nextHolder.GrantedAt, handoverAt)
	}
	if wantExpires := handoverAt.Add(windowTimeout); !nextHolder.ExpiresAt.Equal(wantExpires) {
		t.Errorf("train.status holder expires_at = %v, want %v", nextHolder.ExpiresAt, wantExpires)
	}
	if !nextHolder.ExpiresAt.After(holderA.ExpiresAt) {
		t.Errorf("train.status holder expires_at = %v, want later than original holder expiry %v", nextHolder.ExpiresAt, holderA.ExpiresAt)
	}
	if len(status.SubmitWindow.Waiting) != 0 {
		t.Errorf("train.status waiting after handover = %+v, want none", status.SubmitWindow.Waiting)
	}

	response := f.HTTPFor(f.Project).Post("/api/v1/trains/submit", map[string]any{
		"target": f.Target, "branch": branchB, "head": headB, "base": headA2,
		"tag": "window-b-submit", "requested_by": "engineer-b",
	}, trainL2WithSessionKey(engineerB.Key()))
	response.RequireOK(t)
	acceptedB := trainL2DecodeJSON[trainsvc.SubmitResponse](t, response.Body, "HTTP train.submit by new holder")
	if acceptedB.SegmentID <= 0 || acceptedB.State != "accepted" || acceptedB.Position != 3 {
		t.Fatalf("new holder submit = %+v, want accepted at position 3", acceptedB)
	}
	f.H.WaitTrainIdle()
}
