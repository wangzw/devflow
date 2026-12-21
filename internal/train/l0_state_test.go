package train

import (
	"testing"
	"time"
)

// TestL0FailedActionGuards checks retry, accept, and cancel guards across open,
// ended, terminal, and unknown segment states.
func TestL0FailedActionGuards(t *testing.T) {
	cases := []struct {
		name         string
		state        string
		ended        bool
		wantRetry    bool
		wantAccept   bool
		wantCancel   bool
		cancelTitle  string
		cancelDetail string
	}{
		{name: "accepted open", state: "accepted", wantCancel: true},
		{name: "checking open", state: "checking", wantCancel: true},
		{name: "passed open", state: "passed", wantCancel: true},
		{name: "failed open", state: "failed", wantRetry: true, wantAccept: true, wantCancel: true},
		{name: "failed ended", state: "failed", ended: true, cancelTitle: "segment is not open", cancelDetail: "an ended segment cannot be cancelled"},
		{name: "accepted ended", state: "accepted", ended: true, cancelTitle: "segment is not open", cancelDetail: "an ended segment cannot be cancelled"},
		{name: "landed ended", state: "landed", ended: true, cancelTitle: "segment already landed", cancelDetail: "a landed segment cannot be cancelled"},
		{name: "voided ended", state: "voided", ended: true, cancelTitle: "segment already voided", cancelDetail: "a voided segment cannot be cancelled"},
		{name: "landed without ended", state: "landed", cancelTitle: "segment already landed", cancelDetail: "a landed segment cannot be cancelled"},
		{name: "unknown open", state: "bogus", cancelTitle: "segment is not open", cancelDetail: "the segment is not open"},
		{name: "unknown ended", state: "bogus", ended: true, cancelTitle: "segment is not open", cancelDetail: "the segment is not open"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seg := segmentRow{State: tc.state}
			if tc.ended {
				seg.Ended = wi1TimePtr(time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC))
			}
			retryErr := retryableSegmentProblem(seg)
			acceptErr := acceptableSegmentProblem(seg)
			cancelErr := cancelSegmentStateProblem(seg)
			if (retryErr == nil) != tc.wantRetry {
				t.Fatalf("retryableSegmentProblem() = %v, want nil=%v", retryErr, tc.wantRetry)
			}
			if (acceptErr == nil) != tc.wantAccept {
				t.Fatalf("acceptableSegmentProblem() = %v, want nil=%v", acceptErr, tc.wantAccept)
			}
			if (cancelErr == nil) != tc.wantCancel {
				t.Fatalf("cancelSegmentStateProblem() = %v, want nil=%v", cancelErr, tc.wantCancel)
			}
			if !tc.wantRetry {
				perr := faRequireProblem(t, retryErr, 409, errorCodeInvalidState)
				if perr.Title != "segment is not failed" || perr.Detail != "only failed segments can be retried" {
					t.Fatalf("retry problem = %q/%q, want segment is not failed / only failed segments can be retried", perr.Title, perr.Detail)
				}
			}
			if !tc.wantAccept {
				perr := faRequireProblem(t, acceptErr, 409, errorCodeInvalidState)
				if perr.Title != "segment is not failed" || perr.Detail != "only failed segments can accept a failure" {
					t.Fatalf("accept problem = %q/%q, want segment is not failed / only failed segments can accept a failure", perr.Title, perr.Detail)
				}
			}
			if !tc.wantCancel {
				perr := faRequireProblem(t, cancelErr, 409, errorCodeInvalidState)
				if perr.Title != tc.cancelTitle || perr.Detail != tc.cancelDetail {
					t.Fatalf("cancel problem = %q/%q, want %q/%q", perr.Title, perr.Detail, tc.cancelTitle, tc.cancelDetail)
				}
			}
			if (tc.wantRetry || tc.wantAccept) && !tc.wantCancel {
				t.Fatalf("failed action guards allow retry/accept without cancel for state %q", tc.state)
			}
		})
	}
}

// TestL0RetryTargetGuards checks retry target preconditions and their
// precedence for invalid, paused, and broken targets.
func TestL0RetryTargetGuards(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		target      targetRow
		seg         segmentRow
		wantBroken  bool
		wantAllowed bool
		wantTitle   string
		wantDetail  string
	}{
		{name: "healthy normal", target: targetRow{}, seg: segmentRow{Kind: "segment"}, wantAllowed: true},
		{name: "healthy urgent", target: targetRow{}, seg: segmentRow{Kind: "urgent"}, wantAllowed: true},
		{name: "invalid target", target: targetRow{InvalidAt: wi1TimePtr(now)}, seg: segmentRow{Kind: "segment"}, wantTitle: "target is invalid", wantDetail: "the target is invalid; the segment cannot be retried"},
		{name: "paused target", target: targetRow{Paused: true}, seg: segmentRow{Kind: "segment"}, wantTitle: "target is paused", wantDetail: "a paused target cannot retry a segment"},
		{name: "broken via timestamp", target: targetRow{BrokenAt: wi1TimePtr(now)}, seg: segmentRow{Kind: "segment"}, wantBroken: true, wantTitle: "target is broken", wantDetail: "a broken target can only retry urgent segments"},
		{name: "broken via head only", target: targetRow{BrokenHead: "abc123"}, seg: segmentRow{Kind: "segment"}, wantBroken: true, wantTitle: "target is broken", wantDetail: "a broken target can only retry urgent segments"},
		{name: "broken urgent", target: targetRow{BrokenAt: wi1TimePtr(now), BrokenHead: "abc123"}, seg: segmentRow{Kind: "urgent"}, wantBroken: true, wantAllowed: true},
		{name: "invalid precedes paused", target: targetRow{InvalidAt: wi1TimePtr(now), Paused: true}, seg: segmentRow{Kind: "segment"}, wantTitle: "target is invalid", wantDetail: "the target is invalid; the segment cannot be retried"},
		{name: "paused precedes broken for urgent", target: targetRow{Paused: true, BrokenAt: wi1TimePtr(now)}, seg: segmentRow{Kind: "urgent"}, wantBroken: true, wantTitle: "target is paused", wantDetail: "a paused target cannot retry a segment"},
		{name: "invalid precedes broken for urgent", target: targetRow{InvalidAt: wi1TimePtr(now), BrokenHead: "abc123"}, seg: segmentRow{Kind: "urgent"}, wantBroken: true, wantTitle: "target is invalid", wantDetail: "the target is invalid; the segment cannot be retried"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := failureTargetBroken(tc.target); got != tc.wantBroken {
				t.Fatalf("failureTargetBroken() = %v, want %v", got, tc.wantBroken)
			}
			err := retryTargetProblem(tc.target, tc.seg)
			if tc.wantAllowed {
				if err != nil {
					t.Fatalf("retryTargetProblem() = %v, want nil", err)
				}
				return
			}
			perr := faRequireProblem(t, err, 409, errorCodeInvalidState)
			if perr.Title != tc.wantTitle || perr.Detail != tc.wantDetail {
				t.Fatalf("retry problem = %q/%q, want %q/%q", perr.Title, perr.Detail, tc.wantTitle, tc.wantDetail)
			}
		})
	}
}

// TestL0PausedStateScope checks which segment states count as paused when the target pauses.
func TestL0PausedStateScope(t *testing.T) {
	cases := []struct {
		state string
		want  bool
	}{
		{state: "accepted", want: true},
		{state: "checking", want: true},
		{state: "passed", want: true},
		{state: "failed", want: false},
		{state: "landed", want: false},
		{state: "voided", want: false},
		{state: "", want: false},
		{state: "unknown", want: false},
	}
	for _, tc := range cases {
		if got := statusPausedState(tc.state); got != tc.want {
			t.Errorf("statusPausedState(%q) = %v, want %v", tc.state, got, tc.want)
		}
	}
}
