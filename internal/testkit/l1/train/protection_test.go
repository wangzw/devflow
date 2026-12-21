package l1train

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

// protectionSetupChecking creates a segment whose required check is scripted in
// progress and drives the real train runtime until it is checking with a check
// request pull request.
func protectionSetupChecking(t *testing.T, f *Fixture, branch, checkName string) (base, head string, seg Segment, check Check) {
	t.Helper()
	f.MustSync()
	base = f.TargetHead()
	head, branchBase := f.CreateSegmentBranch(branch, map[string]string{"protection.txt": branch + "\n"})
	if branchBase != base {
		t.Fatalf("segment base = %q, want initial target head %q", branchBase, base)
	}
	check = f.ScriptRequiredCheck(checkName, head, branch)
	f.MustStatus()
	submitted := f.MustSubmit(train.SubmitRequest{
		Branch: branch,
		Head:   head,
		Base:   branchBase,
		Tag:    "protection",
	})
	f.MustTick()
	open := f.RequireOpenSegment(submitted.SegmentID)
	if open.State != "checking" || open.CheckPR == nil || *open.CheckPR <= 0 {
		t.Fatalf("segment after starting checks = %+v, want checking with check_pr", open)
	}
	status := f.MustStatus()
	if status.TargetHead != base || status.NextBase != head {
		t.Fatalf("status after starting checks = target_head %q next_base %q, want %q %q", status.TargetHead, status.NextBase, base, head)
	}
	return base, head, Segment{
		ID:      open.SegmentID,
		Branch:  branch,
		Head:    head,
		Base:    base,
		CheckPR: *open.CheckPR,
		State:   open.State,
	}, check
}

func protectionPatchStatuses(f *Fixture) []int {
	path := "/repos/" + f.Name + "/git/refs/heads/" + f.Target
	var statuses []int
	for _, req := range f.GitHub().Requests() {
		if req.Method == http.MethodPatch && req.Path == path {
			statuses = append(statuses, req.Status)
		}
	}
	return statuses
}

func protectionFindSegment(t *testing.T, status train.StatusResponse, id int64) train.SegmentStatus {
	t.Helper()
	seg, ok := openSegment(status, id)
	if !ok {
		t.Fatalf("segment %d not found in status %+v", id, status)
	}
	return seg
}

type protectionActionResult struct {
	Error     string `json:"error"`
	ErrorKind string `json:"error_kind"`
}

func protectionLatestLandAction(t *testing.T, f *Fixture) (string, protectionActionResult) {
	t.Helper()
	var status, result string
	err := f.SQLDB().QueryRow(
		"SELECT status, result FROM train_actions WHERE kind = ? ORDER BY id DESC LIMIT 1", "land",
	).Scan(&status, &result)
	if err != nil {
		t.Fatalf("reading latest land action: %v", err)
	}
	var decoded protectionActionResult
	if err := json.Unmarshal([]byte(result), &decoded); err != nil {
		t.Fatalf("decoding land action result %q: %v", result, err)
	}
	return status, decoded
}

func protectionLandActionCount(t *testing.T, f *Fixture) int {
	t.Helper()
	var count int
	if err := f.SQLDB().QueryRow("SELECT COUNT(*) FROM train_actions WHERE kind = ?", "land").Scan(&count); err != nil {
		t.Fatalf("counting land actions: %v", err)
	}
	return count
}

type protectionSegmentRecord struct {
	State           string
	AcceptedFailure bool
	AcceptReason    string
	FailedAtNull    bool
}

func protectionLoadSegment(t *testing.T, f *Fixture, id int64) protectionSegmentRecord {
	t.Helper()
	var (
		record   protectionSegmentRecord
		accepted int
		failed   int
	)
	err := f.SQLDB().QueryRow(
		"SELECT state, accepted_failure, accept_reason, failed_at IS NULL FROM train_segments WHERE id = ?", id,
	).Scan(&record.State, &accepted, &record.AcceptReason, &failed)
	if err != nil {
		t.Fatalf("reading segment %d: %v", id, err)
	}
	record.AcceptedFailure = accepted != 0
	record.FailedAtNull = failed != 0
	return record
}

func protectionEventSummary(t *testing.T, f *Fixture, segmentID int64) (passed, acceptedFailure, landed bool) {
	t.Helper()
	events := f.MustEvents("0")
	for _, event := range events.Events {
		if event.SegmentID != segmentID {
			continue
		}
		switch event.Type {
		case "segment_passed":
			passed = true
			if event.AcceptedFailure {
				acceptedFailure = true
			}
		case "segment_landed":
			landed = true
		}
	}
	return passed, acceptedFailure, landed
}

// protectionRequireBranchProtected requires the landing error contract at the
// service boundary: *apperr.Error with code branch-protected, 409 status and
// problem type urn:devflow:branch-protected carrying the GitHub detail.
func protectionRequireBranchProtected(t *testing.T, err error, wantDetail string) {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want 409 branch-protected")
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr == nil {
		t.Fatalf("error = %T %v, want *apperr.Error branch-protected", err, err)
	}
	if appErr.Code != apperr.BranchProtected {
		t.Fatalf("apperr code = %q, want %q", appErr.Code, apperr.BranchProtected)
	}
	if got := appErr.StatusCode(); got != http.StatusConflict {
		t.Fatalf("error status = %d (%v), want 409 branch-protected", got, err)
	}
	problem := appErr.Problem()
	if problem.Type != apperr.ProblemType(apperr.BranchProtected) {
		t.Fatalf("problem type = %q, want %q", problem.Type, apperr.ProblemType(apperr.BranchProtected))
	}
	if problem.Status != http.StatusConflict {
		t.Fatalf("problem status = %d, want 409", problem.Status)
	}
	if !strings.Contains(strings.ToLower(problem.Detail), strings.ToLower(wantDetail)) {
		t.Fatalf("problem detail = %q, want containing %q", problem.Detail, wantDetail)
	}
}

// TestProtectionRejectsLanding checks that a push restriction on the protected
// target keeps the passed segment open and blocked_by=branch_protected, records
// the failed land action and retries to landing after the restriction clears.
func TestProtectionRejectsLanding(t *testing.T) {
	f := NewFixture(t, WithProject("example/protection")).Start()
	base, head, seg, check := protectionSetupChecking(t, f, "train/main/protected", "unit")

	beforeStatus := f.MustStatus()
	beforeSeg := f.RequireOpenSegment(seg.ID)
	if beforeStatus.NextBase != head || beforeSeg.Base != base || beforeSeg.Head != head {
		t.Fatalf("status before landing = next_base %q segment base %q head %q, want %q %q %q",
			beforeStatus.NextBase, beforeSeg.Base, beforeSeg.Head, head, base, head)
	}

	f.CompleteCheck(check, "success")
	f.GitHub().SetPushRestriction(f.Name, f.Target, "block direct pushes")

	_, err := f.Sync()
	protectionRequireBranchProtected(t, err, "protected")
	f.WaitIdle()
	f.RequireState(seg.ID, "passed")

	status := f.MustStatus()
	afterSeg := protectionFindSegment(t, status, seg.ID)
	if afterSeg.State != "passed" {
		t.Fatalf("segment state = %q, want passed", afterSeg.State)
	}
	if afterSeg.BlockedBy != "branch_protected" {
		t.Fatalf("segment blocked_by = %q, want branch_protected", afterSeg.BlockedBy)
	}
	if afterSeg.BlockedDetail == nil || !strings.Contains(strings.ToLower(*afterSeg.BlockedDetail), "protected") {
		t.Fatalf("segment blocked_detail = %v, want branch protection detail", afterSeg.BlockedDetail)
	}
	if status.TargetHead != base {
		t.Fatalf("target head = %s, want unchanged %s", status.TargetHead, base)
	}
	if status.NextBase != head {
		t.Fatalf("next_base = %q, want unchanged %q", status.NextBase, head)
	}
	if afterSeg.Base != base || afterSeg.Head != head {
		t.Fatalf("segment base/head = %q/%q, want unchanged %q/%q", afterSeg.Base, afterSeg.Head, base, head)
	}
	if remote, ok := f.Repo.RemoteHead(f.Target); !ok || remote != base {
		t.Fatalf("remote target head = %q (exists=%t), want unchanged %s", remote, ok, base)
	}

	passed, acceptedFailure, landed := protectionEventSummary(t, f, seg.ID)
	if !passed || acceptedFailure || landed {
		t.Fatalf("events for segment %d = passed %t accepted_failure %t landed %t, want segment_passed without landed or acceptance", seg.ID, passed, acceptedFailure, landed)
	}

	patches := protectionPatchStatuses(f)
	if len(patches) == 0 || patches[len(patches)-1] != http.StatusUnprocessableEntity {
		t.Fatalf("PATCH target statuses = %v, want last 422", patches)
	}
	actionStatus, actionResult := protectionLatestLandAction(t, f)
	if actionStatus != "failed" || actionResult.ErrorKind != "branch-protected" || !strings.Contains(strings.ToLower(actionResult.Error), "protected") {
		t.Fatalf("land action = status %q result %+v, want failed branch-protected with protection detail", actionStatus, actionResult)
	}

	f.GitHub().SetPushRestriction(f.Name, f.Target, "")
	if _, err := f.Sync(); err != nil {
		t.Fatalf("Sync after clearing push restriction: %v", err)
	}
	f.WaitIdle()
	f.RequireState(seg.ID, "landed")

	status = f.MustStatus()
	if status.TargetHead != head || status.NextBase != head || len(status.Segments) != 0 {
		t.Fatalf("status after retry = %+v, want target_head/next_base %s and no open segments", status, head)
	}
	if remote, ok := f.Repo.RemoteHead(f.Target); !ok || remote != head {
		t.Fatalf("remote target head = %q (exists=%t), want %s", remote, ok, head)
	}
	patches = protectionPatchStatuses(f)
	if len(patches) < 2 || patches[len(patches)-1] != http.StatusOK {
		t.Fatalf("PATCH target statuses after clearing restriction = %v, want retry ending in 200", patches)
	}
	passed, _, landed = protectionEventSummary(t, f, seg.ID)
	if !passed || !landed {
		t.Fatalf("events after retry = passed %t landed %t, want segment_passed and segment_landed", passed, landed)
	}
}

// TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass covers baseline
// 0912e662: GitHub's required status check 422 messages map to branch-protected,
// and train.accept only changes SQLite without bypassing required checks.
func TestRequired422MapsBranchProtectedAndAcceptDoesNotBypass(t *testing.T) {
	cases := []struct {
		name        string
		prepare     func(t *testing.T, f *Fixture, head string, check Check)
		wantMessage string
		retryLands  bool
	}{
		{
			name:        "required status check failing maps to branch-protected",
			wantMessage: `Required status check "gate" is failing.`,
			retryLands:  true,
		},
		{
			name: "required status check expected maps to branch-protected",
			prepare: func(t *testing.T, f *Fixture, head string, _ Check) {
				t.Helper()
				f.GitHub().SetChecks(f.Name, head)
			},
			wantMessage: `Required status check "gate" is expected.`,
		},
		{
			name: "required status check queued maps to branch-protected",
			prepare: func(t *testing.T, f *Fixture, head string, check Check) {
				t.Helper()
				f.GitHub().SetChecks(f.Name, head, fakegithub.CheckRun{
					ID:           check.CheckID,
					Name:         check.Name,
					Status:       "in_progress",
					CheckSuiteID: check.SuiteID,
					HeadSHA:      head,
				})
			},
			wantMessage: `Required status check "gate" is queued.`,
		},
		{
			name: "multiple unmet required checks map to branch-protected",
			prepare: func(t *testing.T, f *Fixture, _ string, _ Check) {
				t.Helper()
				f.GitHub().SetRuleset(f.Name, f.Target, fakegithub.RequiredCheck{Context: "lint"})
			},
			wantMessage: "Required status checks must pass",
		},
		{
			name: "ruleset required status check maps to branch-protected",
			prepare: func(t *testing.T, f *Fixture, _ string, _ Check) {
				t.Helper()
				f.GitHub().SetProtection(f.Name, f.Target)
				f.GitHub().SetRuleset(f.Name, f.Target, fakegithub.RequiredCheck{Context: "gate"})
			},
			wantMessage: `Required status check "gate" is failing.`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := NewFixture(t, WithProject("example/required422")).Start()
			base, head, seg, check := protectionSetupChecking(t, f, "train/main/required-422", "gate")

			f.CompleteCheck(check, "failure")
			f.MustTick()
			f.RequireState(seg.ID, "failed")

			accepted, err := f.Service().Accept(context.Background(), train.AcceptRequest{
				ID:          seg.ID,
				Reason:      "known flaky",
				RequestedBy: f.SessionName,
			})
			if err != nil {
				t.Fatalf("Accept: %v", err)
			}
			if accepted.State != "passed" {
				t.Fatalf("Accept state = %q, want passed", accepted.State)
			}
			if patches := protectionPatchStatuses(f); len(patches) != 0 {
				t.Fatalf("PATCH target statuses after Accept = %v, want none", patches)
			}
			if count := protectionLandActionCount(t, f); count != 0 {
				t.Fatalf("land actions after Accept = %d, want 0", count)
			}
			row := protectionLoadSegment(t, f, seg.ID)
			if row.State != "passed" || !row.AcceptedFailure || row.AcceptReason != "known flaky" || !row.FailedAtNull {
				t.Fatalf("segment after Accept = %+v, want passed accepted failure with reason and no failed_at", row)
			}
			if remote, ok := f.Repo.RemoteHead(f.Target); !ok || remote != base {
				t.Fatalf("remote target head after Accept = %q (exists=%t), want unchanged %s", remote, ok, base)
			}

			if tc.prepare != nil {
				tc.prepare(t, f, head, check)
			}
			_, err = f.Sync()
			protectionRequireBranchProtected(t, err, tc.wantMessage)
			f.WaitIdle()

			row = protectionLoadSegment(t, f, seg.ID)
			if row.State != "passed" || !row.AcceptedFailure || row.AcceptReason != "known flaky" {
				t.Fatalf("segment after rejected landing = %+v, want passed accepted failure not landed", row)
			}
			status := f.MustStatus()
			blocked := protectionFindSegment(t, status, seg.ID)
			if blocked.State != "passed" || blocked.BlockedBy != "branch_protected" ||
				blocked.BlockedDetail == nil || !strings.Contains(*blocked.BlockedDetail, tc.wantMessage) {
				t.Fatalf("status segment = state %q blocked_by %q blocked_detail %v, want passed branch_protected containing %q",
					blocked.State, blocked.BlockedBy, blocked.BlockedDetail, tc.wantMessage)
			}
			if status.TargetHead != base || status.NextBase != head {
				t.Fatalf("status after rejected landing = target_head %q next_base %q, want %q %q", status.TargetHead, status.NextBase, base, head)
			}
			if remote, ok := f.Repo.RemoteHead(f.Target); !ok || remote != base {
				t.Fatalf("remote target head after rejected landing = %q (exists=%t), want unchanged %s", remote, ok, base)
			}
			patches := protectionPatchStatuses(f)
			if len(patches) == 0 || patches[len(patches)-1] != http.StatusUnprocessableEntity {
				t.Fatalf("PATCH target statuses = %v, want last 422", patches)
			}
			actionStatus, actionResult := protectionLatestLandAction(t, f)
			if actionStatus != "failed" || actionResult.ErrorKind != "branch-protected" || !strings.Contains(actionResult.Error, tc.wantMessage) {
				t.Fatalf("land action = status %q result %+v, want failed branch-protected containing %q", actionStatus, actionResult, tc.wantMessage)
			}
			passed, acceptedFailure, landed := protectionEventSummary(t, f, seg.ID)
			if !passed || !acceptedFailure || landed {
				t.Fatalf("events after rejected landing = passed %t accepted_failure %t landed %t, want accepted segment_passed without segment_landed", passed, acceptedFailure, landed)
			}

			if !tc.retryLands {
				return
			}
			f.CompleteCheck(check, "success")
			if _, err := f.Sync(); err != nil {
				t.Fatalf("Sync after required check passed: %v", err)
			}
			f.WaitIdle()
			f.RequireState(seg.ID, "landed")
			status = f.MustStatus()
			if status.TargetHead != head || status.NextBase != head || len(status.Segments) != 0 {
				t.Fatalf("status after retry = %+v, want target_head/next_base %s and no open segments", status, head)
			}
			if remote, ok := f.Repo.RemoteHead(f.Target); !ok || remote != head {
				t.Fatalf("remote target head after retry = %q (exists=%t), want %s", remote, ok, head)
			}
			patches = protectionPatchStatuses(f)
			if len(patches) < 2 || patches[len(patches)-1] != http.StatusOK {
				t.Fatalf("PATCH target statuses after retry = %v, want retry ending in 200", patches)
			}
			_, _, landed = protectionEventSummary(t, f, seg.ID)
			if !landed {
				t.Fatalf("events after retry lack segment_landed for segment %d", seg.ID)
			}
		})
	}
}
