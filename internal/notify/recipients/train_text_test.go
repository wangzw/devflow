package recipients_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
)

func trainTextOf(t *testing.T, ev train.SourceEvent, facts recipients.Facts) string {
	t.Helper()
	got := recipients.FromTrain(ev, facts)
	if len(got) != 1 {
		t.Fatalf("FromTrain(%s) produced %d results, want 1", ev.Type, len(got))
	}
	return got[0].Text
}

func checkTrainText(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("text mismatch\n got: %q\nwant: %q", got, want)
	}
}

func trainTextFacts(units []ledger.Item) recipients.Facts {
	return recipients.Facts{
		Project: external.Project{ID: 1, Name: "example/app", Target: "main"},
		Units:   units,
	}
}

// TestTrainTextSegmentEvents checks exact segment notification bodies, unit lines, branch and head lines, and omitted empty lines.
func TestTrainTextSegmentEvents(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	unitA := ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "First", Issue: 41, Owner: 101, Assignee: 102}
	unitB := ledger.Item{ID: 13, Kind: ledger.KindUnit, Title: "Second", Issue: 42, Owner: 103, Assignee: 104}

	t.Run("segment-failed", func(t *testing.T) {
		t.Parallel()
		failure := train.FailureEvidence{
			Checks: []train.FailureCheck{{
				Check:     "failed-check-name",
				Job:       pointer("secret-job"),
				Tests:     []string{"TestSecret"},
				LogURL:    pointer("https://log.example/secret"),
				TargetURL: pointer("https://target.example/secret"),
			}},
			DiffFiles: []string{"secret-file.go"},
		}
		payload := train.SegmentFailedPayload{
			Target: "payload-target", SchemaVersion: 1, SegmentID: 31,
			RunIDs: []int64{900}, Failure: failure,
		}
		ev := trainTestEvent("segment_failed", payload, true)
		got := trainTextOf(t, ev, trainTextFacts([]ledger.Item{unitA}))
		checkTrainText(t, got,
			"Segment 31 on main failed checks\n"+
				"Unit: Unit 12 (example/app#41 First)\n"+
				"Branch: feature/train\n"+
				"Head a1b2c3d")
		for _, forbidden := range []string{
			"failed-check-name", "secret-job", "TestSecret",
			"log.example", "target.example", "secret-file.go", "payload-target",
		} {
			if strings.Contains(got, forbidden) {
				t.Errorf("segment-failed text %q contains failure evidence %q", got, forbidden)
			}
		}
	})

	t.Run("segment-voided detail before units and source columns", func(t *testing.T) {
		t.Parallel()
		payload := train.SegmentVoidedPayload{
			Target: "payload-target", SchemaVersion: 1, SegmentID: 31,
			Branch: "payload-branch", Head: trainTestOldHead2,
			Reason: "timeout", ReasonDetail: "reason line\nsecond line",
			By: "system", NextBase: trainTestCommit,
		}
		ev := trainTestEvent("segment_voided", payload, true)
		got := trainTextOf(t, ev, trainTextFacts([]ledger.Item{unitA}))
		checkTrainText(t, got,
			"Segment 31 on main voided: timeout\n"+
				"Detail: reason line\nsecond line\n"+
				"Unit: Unit 12 (example/app#41 First)\n"+
				"Branch: feature/train\n"+
				"Head a1b2c3d")
		for _, forbidden := range []string{"payload-target", "payload-branch", trainTestOldHead2[:7]} {
			if strings.Contains(got, forbidden) {
				t.Errorf("segment-voided text %q contains payload copy %q", got, forbidden)
			}
		}
	})

	t.Run("segment-voided empty reason omits colon", func(t *testing.T) {
		t.Parallel()
		payload := train.SegmentVoidedPayload{
			SegmentID: 31, Branch: "payload-branch", Head: trainTestOldHead,
			Reason: "", ReasonDetail: "", By: "system", NextBase: trainTestCommit,
		}
		ev := trainTestEvent("segment_voided", payload, true)
		ev.SegmentBranch = ""
		ev.SegmentHead = ""
		ev.SegmentSessionID = 105
		got := trainTextOf(t, ev, trainTextFacts(nil))
		checkTrainText(t, got, "Segment 31 on main voided")
	})

	t.Run("segment-blocked detail order and multiple units", func(t *testing.T) {
		t.Parallel()
		payload := train.SegmentBlockedPayload{
			Target: "payload-target", SchemaVersion: 1, SegmentID: 31,
			BlockedBy: "branch_protected", Detail: "github says\nsecond line",
		}
		ev := trainTestEvent("segment_blocked", payload, true)
		got := trainTextOf(t, ev, recipients.Facts{
			Project: project,
			Units:   []ledger.Item{unitA, unitB},
		})
		checkTrainText(t, got,
			"Segment 31 on main blocked: branch_protected\n"+
				"Detail: github says\nsecond line\n"+
				"Unit: Unit 12 (example/app#41 First)\n"+
				"Unit: Unit 13 (example/app#42 Second)\n"+
				"Branch: feature/train\n"+
				"Head a1b2c3d")
	})

	t.Run("segment-blocked omits empty detail branch and head", func(t *testing.T) {
		t.Parallel()
		payload := train.SegmentBlockedPayload{
			SegmentID: 31, BlockedBy: "branch_protected", Detail: "",
		}
		ev := trainTestEvent("segment_blocked", payload, true)
		ev.SegmentBranch = ""
		ev.SegmentHead = ""
		got := trainTextOf(t, ev, trainTextFacts([]ledger.Item{unitA}))
		checkTrainText(t, got,
			"Segment 31 on main blocked: branch_protected\n"+
				"Unit: Unit 12 (example/app#41 First)")
	})
}

// TestTrainTextBreakageEvents checks breakage opened and closed bodies, failing check names only, and external fixes.
func TestTrainTextBreakageEvents(t *testing.T) {
	t.Parallel()
	facts := recipients.Facts{
		Project: external.Project{ID: 1, Name: "example/app", Target: "main"},
		Owners:  []session.SessionID{101},
	}
	t.Run("breakage-opened lists check names only", func(t *testing.T) {
		t.Parallel()
		payload := train.TargetBreakageOpenedPayload{
			Target: "main", SchemaVersion: 1, Since: trainTestAt,
			Failing: []train.FailureCheck{
				{
					Check: "build", Job: pointer("secret-job"), Tests: []string{"TestSecret"},
					LogURL: pointer("https://log.example/secret"), TargetURL: pointer("https://target.example/secret"),
				},
				{Check: "", Job: pointer("empty-check-job"), Tests: []string{"TestEmpty"}},
				{Check: "lint"},
			},
			LastPassed: trainTestCommit,
		}
		ev := trainTestEvent("target_breakage_opened", payload, false)
		got := trainTextOf(t, ev, facts)
		checkTrainText(t, got,
			"Target main is broken\n"+
				"Failing: build, lint\n"+
				"Last passed a1b2c3d")
		for _, forbidden := range []string{
			"secret-job", "TestSecret", "log.example", "target.example",
			"empty-check-job", "TestEmpty", "Failing: ,",
		} {
			if strings.Contains(got, forbidden) {
				t.Errorf("breakage-opened text %q contains failure evidence %q", got, forbidden)
			}
		}
	})

	t.Run("breakage-opened omits empty optional lines", func(t *testing.T) {
		t.Parallel()
		payload := train.TargetBreakageOpenedPayload{
			Target: "main", Since: trainTestAt, Failing: []train.FailureCheck{}, LastPassed: "",
		}
		ev := trainTestEvent("target_breakage_opened", payload, false)
		checkTrainText(t, trainTextOf(t, ev, facts), "Target main is broken")
	})

	closedCases := []struct {
		name    string
		fixedBy train.FixedBy
		want    string
	}{
		{
			name:    "segment fix",
			fixedBy: train.FixedBy{SegmentID: 35, Head: trainTestCommit},
			want:    "Target main is no longer broken\nFixed by segment 35, head a1b2c3d",
		},
		{
			name:    "segment fix without head",
			fixedBy: train.FixedBy{SegmentID: 35},
			want:    "Target main is no longer broken\nFixed by segment 35",
		},
		{
			name:    "external fix",
			fixedBy: train.FixedBy{Head: trainTestCommit},
			want:    "Target main is no longer broken\nFixed externally, head a1b2c3d",
		},
		{
			name:    "zero fixed by omits line",
			fixedBy: train.FixedBy{},
			want:    "Target main is no longer broken",
		},
	}
	for _, tc := range closedCases {
		t.Run("breakage-closed "+tc.name, func(t *testing.T) {
			t.Parallel()
			payload := train.TargetBreakageClosedPayload{
				Target: "main", Since: trainTestAt, ClosedAt: trainTestAt, FixedBy: tc.fixedBy,
			}
			ev := trainTestEvent("target_breakage_closed", payload, false)
			got := trainTextOf(t, ev, facts)
			checkTrainText(t, got, tc.want)
			if strings.Contains(got, "segment 0") {
				t.Errorf("breakage-closed text %q names segment 0", got)
			}
		})
	}
}

// TestTrainTextPauseResume checks exact paused and resumed bodies, external text verbatim, and omitted empty lines.
func TestTrainTextPauseResume(t *testing.T) {
	t.Parallel()
	facts := recipients.Facts{
		Project: external.Project{ID: 1, Name: "example/app", Target: "main"},
		Owners:  []session.SessionID{101},
	}
	pausedCase := func(t *testing.T, reason, requestedBy, want string) {
		t.Helper()
		payload := train.TargetPausedPayload{
			Target: "main", Since: trainTestAt, Reason: reason, RequestedBy: requestedBy,
		}
		ev := trainTestEvent("target_paused", payload, false)
		checkTrainText(t, trainTextOf(t, ev, facts), want)
	}
	t.Run("paused all lines", func(t *testing.T) {
		t.Parallel()
		pausedCase(t, "maintenance window\npart 2", "user-a",
			"Target main paused\nReason: maintenance window\npart 2\nRequested by: user-a")
	})
	t.Run("paused empty reason", func(t *testing.T) {
		t.Parallel()
		pausedCase(t, "", "user-a", "Target main paused\nRequested by: user-a")
	})
	t.Run("paused empty requested by", func(t *testing.T) {
		t.Parallel()
		pausedCase(t, "maintenance", "", "Target main paused\nReason: maintenance")
	})
	t.Run("paused empty optional lines", func(t *testing.T) {
		t.Parallel()
		pausedCase(t, "", "", "Target main paused")
	})
	t.Run("resumed all lines", func(t *testing.T) {
		t.Parallel()
		payload := train.TargetResumedPayload{
			Target: "main", Since: trainTestAt, Reason: "fixed", RequestedBy: "user-b",
		}
		ev := trainTestEvent("target_resumed", payload, false)
		checkTrainText(t, trainTextOf(t, ev, facts),
			"Target main resumed\nReason: fixed\nRequested by: user-b")
	})
	t.Run("resumed empty reason", func(t *testing.T) {
		t.Parallel()
		payload := train.TargetResumedPayload{
			Target: "main", Since: trainTestAt, Reason: "", RequestedBy: "user-b",
		}
		ev := trainTestEvent("target_resumed", payload, false)
		checkTrainText(t, trainTextOf(t, ev, facts),
			"Target main resumed\nRequested by: user-b")
	})
}

// TestTrainTextTargetChange checks externally changed and missing target bodies, head shortening, and voided segment lists.
func TestTrainTextTargetChange(t *testing.T) {
	t.Parallel()
	facts := recipients.Facts{
		Project: external.Project{ID: 1, Name: "example/app", Target: "main"},
		Owners:  []session.SessionID{101},
	}
	changedCases := []struct {
		name   string
		prev   string
		next   string
		voided []int64
		want   string
	}{
		{
			name:   "from to and voided",
			prev:   trainTestCommit,
			next:   trainTestCommit2,
			voided: []int64{31, 32},
			want: "Target main changed outside the merge train\n" +
				"From a1b2c3d to e4f5a6b\n" +
				"Voided segments: 31, 32",
		},
		{
			name:   "missing head omits from line",
			prev:   trainTestCommit,
			next:   "",
			voided: []int64{31},
			want:   "Target main changed outside the merge train\nVoided segments: 31",
		},
		{
			name:   "empty voided omits line",
			prev:   trainTestCommit,
			next:   trainTestCommit2,
			voided: nil,
			want:   "Target main changed outside the merge train\nFrom a1b2c3d to e4f5a6b",
		},
		{
			name:   "all optional empty",
			prev:   "",
			next:   "",
			voided: nil,
			want:   "Target main changed outside the merge train",
		},
	}
	for _, tc := range changedCases {
		t.Run("changed "+tc.name, func(t *testing.T) {
			t.Parallel()
			payload := train.TargetChangedExternallyPayload{
				Target: "main", SchemaVersion: 1,
				PreviousHead: tc.prev, NewHead: tc.next, VoidedSegments: tc.voided,
			}
			ev := trainTestEvent("target_changed_externally", payload, false)
			checkTrainText(t, trainTextOf(t, ev, facts), tc.want)
		})
	}

	missingCases := []struct {
		name   string
		head   string
		voided []int64
		want   string
	}{
		{
			name:   "last head and voided",
			head:   trainTestCommit,
			voided: []int64{31, 32},
			want:   "Target main no longer exists\nLast head a1b2c3d\nVoided segments: 31, 32",
		},
		{
			name:   "empty last head",
			head:   "",
			voided: []int64{31},
			want:   "Target main no longer exists\nVoided segments: 31",
		},
		{
			name:   "empty voided",
			head:   trainTestCommit,
			voided: nil,
			want:   "Target main no longer exists\nLast head a1b2c3d",
		},
		{
			name:   "all optional empty",
			head:   "",
			voided: nil,
			want:   "Target main no longer exists",
		},
	}
	for _, tc := range missingCases {
		t.Run("missing "+tc.name, func(t *testing.T) {
			t.Parallel()
			payload := train.TargetMissingPayload{
				Target: "main", SchemaVersion: 1, LastHead: tc.head, VoidedSegments: tc.voided,
			}
			ev := trainTestEvent("target_missing", payload, false)
			checkTrainText(t, trainTextOf(t, ev, facts), tc.want)
		})
	}
}

// TestTrainTextCapacity checks the capacity body including zero-value open and capacity counts.
func TestTrainTextCapacity(t *testing.T) {
	t.Parallel()
	facts := recipients.Facts{
		Project: external.Project{ID: 1, Name: "example/app", Target: "main"},
		Owners:  []session.SessionID{101},
	}
	cases := []struct {
		name     string
		open     int
		capacity int
		want     string
	}{
		{"open and capacity", 3, 4, "Target main has free capacity again\nOpen segments: 3 of 4"},
		{"zero values always written", 0, 0, "Target main has free capacity again\nOpen segments: 0 of 0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := train.TargetCapacityAvailablePayload{
				Target: "main", SchemaVersion: 1, Open: tc.open, Capacity: tc.capacity,
			}
			ev := trainTestEvent("target_capacity_available", payload, false)
			checkTrainText(t, trainTextOf(t, ev, facts), tc.want)
		})
	}
}

// TestTrainTextSubmitWindowGranted checks the granted window body lines and
// that an empty tag omits its line.
func TestTrainTextSubmitWindowGranted(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.FixedZone("CST", 8*3600)
	t.Cleanup(func() { time.Local = oldLocal })
	facts := recipients.Facts{
		Project: external.Project{ID: 1, Name: "example/app", Target: "main"},
		Owners:  []session.SessionID{101},
	}
	t.Run("all lines", func(t *testing.T) {
		payload := train.SubmitWindowGrantedPayload{
			Target: "main", WindowID: 41, Tag: "#41", RequestedBy: "user-a",
			NextBase: trainTestCommit, ExpiresAt: trainTestExpiresAt, Queued: true,
		}
		ev := trainTestEvent("submit_window_granted", payload, false)
		ev.WindowSessionID = 105
		got := trainTextOf(t, ev, facts)
		checkTrainText(t, got,
			"Submit window on main granted\n"+
				"Tag: #41\n"+
				"Next base a1b2c3d\n"+
				"Expires at 2026-12-26T15:04:05+08:00")
	})
	t.Run("empty tag omits line", func(t *testing.T) {
		payload := train.SubmitWindowGrantedPayload{
			Target: "main", WindowID: 41, Tag: "", RequestedBy: "user-a",
			NextBase: trainTestCommit, ExpiresAt: trainTestExpiresAt, Queued: true,
		}
		ev := trainTestEvent("submit_window_granted", payload, false)
		ev.WindowSessionID = 105
		got := trainTextOf(t, ev, facts)
		checkTrainText(t, got,
			"Submit window on main granted\n"+
				"Next base a1b2c3d\n"+
				"Expires at 2026-12-26T15:04:05+08:00")
	})
}

// TestTrainTextProcessEventsSkipBody checks process, landing and unknown events produce no result or text even with malformed payloads.
func TestTrainTextProcessEventsSkipBody(t *testing.T) {
	t.Parallel()
	facts := recipients.Facts{
		Project: external.Project{ID: 1, Name: "example/app", Target: "main"},
		Owners:  []session.SessionID{101},
		Units:   []ledger.Item{{ID: 12, Kind: ledger.KindUnit, Title: "First", Issue: 41, Owner: 101}},
	}
	for _, eventType := range []string{
		"segment_accepted", "segment_retry_requested", "run_started",
		"run_finished", "segment_passed", "segment_landed", "unknown_event",
	} {
		ev := train.SourceEvent{
			ID:      1,
			Project: 1,
			Target:  "main",
			Type:    eventType,
			At:      trainTestAt,
			Payload: json.RawMessage(`{`),
		}
		got := recipients.FromTrain(ev, facts)
		if got == nil || len(got) != 0 {
			t.Errorf("FromTrain(%s) = %#v, want non-nil empty slice", eventType, got)
		}
	}
}
