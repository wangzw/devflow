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
