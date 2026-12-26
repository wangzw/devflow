package recipients_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
)

const (
	trainTestCommit   = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	trainTestCommit2  = "e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3"
	trainTestOldHead  = "111111122222223333333444444455555556666666"
	trainTestOldHead2 = "999999988888887777777666666555555444444333"
)

var trainTestAt = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

var trainTestExpiresAt = time.Date(2026, 12, 26, 7, 4, 5, 0, time.UTC)

// TestTrainEventNames checks the eleven train notification event names are distinct expected hyphenated strings.
func TestTrainEventNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value string
		want  string
	}{
		{"segment-failed", recipients.EventSegmentFailed, "segment-failed"},
		{"segment-voided", recipients.EventSegmentVoided, "segment-voided"},
		{"segment-blocked", recipients.EventSegmentBlocked, "segment-blocked"},
		{"target-breakage-opened", recipients.EventTargetBreakageOpened, "target-breakage-opened"},
		{"target-breakage-closed", recipients.EventTargetBreakageClosed, "target-breakage-closed"},
		{"target-paused", recipients.EventTargetPaused, "target-paused"},
		{"target-resumed", recipients.EventTargetResumed, "target-resumed"},
		{"target-changed-externally", recipients.EventTargetChangedExternally, "target-changed-externally"},
		{"target-missing", recipients.EventTargetMissing, "target-missing"},
		{"target-capacity-available", recipients.EventTargetCapacityAvailable, "target-capacity-available"},
		{"submit-window-granted", recipients.EventSubmitWindowGranted, "submit-window-granted"},
	}
	seen := make(map[string]string, len(cases))
	for _, tc := range cases {
		if tc.value != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.value, tc.want)
		}
		if previous, ok := seen[tc.value]; ok {
			t.Errorf("%s duplicates %s", tc.name, previous)
		}
		seen[tc.value] = tc.name
	}
	if len(cases) != 11 {
		t.Fatalf("event case count = %d, want 11", len(cases))
	}
	windowCases := []struct {
		eventType string
		want      string
	}{
		{"submit_window_granted", recipients.EventSubmitWindowGranted},
		{"submit_window_claimed", ""},
		{"submit_window_ended", ""},
	}
	for _, tc := range windowCases {
		tc := tc
		t.Run(tc.eventType, func(t *testing.T) {
			t.Parallel()
			ev := trainTestEvent(tc.eventType, trainTestPayloadFor(tc.eventType), false)
			ev.WindowSessionID = 105
			got := recipients.FromTrain(ev, recipients.Facts{})
			if tc.want == "" {
				checkLookup(t, got)
				return
			}
			checkLookup(t, got, lookupWant{event: tc.want, recipients: []session.SessionID{105}})
		})
	}
}

func trainTestEvent(eventType string, payload any, segment bool) train.SourceEvent {
	ev := train.SourceEvent{
		ID:      77,
		Project: 1,
		Target:  "main",
		Type:    eventType,
		At:      trainTestAt,
		Payload: mustJSON(payload),
	}
	if segment {
		ev.SegmentID = 31
		ev.SegmentBranch = "feature/train"
		ev.SegmentHead = trainTestCommit
	}
	return ev
}

func trainTestPayloadFor(eventType string) any {
	switch eventType {
	case "segment_failed":
		return train.SegmentFailedPayload{
			SegmentID: 31,
			RunIDs:    []int64{900},
			Failure:   train.FailureEvidence{},
		}
	case "segment_voided":
		return train.SegmentVoidedPayload{
			SegmentID: 31, Branch: "old", Head: trainTestOldHead,
			Reason: "timeout", ReasonDetail: "", By: "system", NextBase: trainTestCommit,
		}
	case "segment_blocked":
		return train.SegmentBlockedPayload{
			SegmentID: 31, BlockedBy: "branch_protected", Detail: "protected branch",
		}
	case "target_breakage_opened":
		return train.TargetBreakageOpenedPayload{
			Target: "main", Since: trainTestAt,
			Failing:    []train.FailureCheck{{Check: "build"}},
			LastPassed: trainTestCommit,
		}
	case "target_breakage_closed":
		return train.TargetBreakageClosedPayload{
			Target: "main", Since: trainTestAt, ClosedAt: trainTestAt,
			FixedBy: train.FixedBy{SegmentID: 35, Head: trainTestCommit},
		}
	case "target_paused":
		return train.TargetPausedPayload{
			Target: "main", Since: trainTestAt, Reason: "maintenance", RequestedBy: "user-a",
		}
	case "target_resumed":
		return train.TargetResumedPayload{
			Target: "main", Since: trainTestAt, Reason: "done", RequestedBy: "user-a",
		}
	case "target_changed_externally":
		return train.TargetChangedExternallyPayload{
			Target: "main", PreviousHead: trainTestOldHead, NewHead: trainTestCommit,
			VoidedSegments: []int64{31, 32},
		}
	case "target_missing":
		return train.TargetMissingPayload{
			Target: "main", LastHead: trainTestOldHead, VoidedSegments: []int64{31},
		}
	case "target_capacity_available":
		return train.TargetCapacityAvailablePayload{
			Target: "main", Open: 2, Capacity: 4,
		}
	case "submit_window_claimed":
		return train.SubmitWindowClaimedPayload{
			Target: "main", WindowID: 42, Tag: "#42", RequestedBy: "user-b", Position: 1,
		}
	case "submit_window_granted":
		return train.SubmitWindowGrantedPayload{
			Target: "main", WindowID: 41, Tag: "#41", RequestedBy: "user-a",
			NextBase: trainTestCommit, ExpiresAt: trainTestExpiresAt, Queued: true,
		}
	case "submit_window_ended":
		return train.SubmitWindowEndedPayload{
			Target: "main", WindowID: 43, Tag: "#43", RequestedBy: "user-c",
			EndReason: "released", Segments: 2, Submitted: 1,
		}
	default:
		panic("unknown train test event type " + eventType)
	}
}

// TestFromTrainMapping checks the eleven notification mappings, window events that notify nobody, the six process and landing events, and unknown types.
func TestFromTrainMapping(t *testing.T) {
	t.Parallel()
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	unit := ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "First", Issue: 41, Owner: 101, Assignee: 102}
	segmentCases := []struct {
		eventType string
		want      string
	}{
		{"segment_failed", recipients.EventSegmentFailed},
		{"segment_voided", recipients.EventSegmentVoided},
		{"segment_blocked", recipients.EventSegmentBlocked},
	}
	for _, tc := range segmentCases {
		t.Run(tc.eventType, func(t *testing.T) {
			t.Parallel()
			ev := trainTestEvent(tc.eventType, trainTestPayloadFor(tc.eventType), true)
			ev.SegmentSessionID = 103
			got := recipients.FromTrain(ev, recipients.Facts{
				Project: project,
				Units:   []ledger.Item{unit},
			})
			checkLookup(t, got, lookupWant{event: tc.want, recipients: []session.SessionID{101, 102, 103}})
		})
	}
	targetCases := []struct {
		eventType string
		want      string
	}{
		{"target_breakage_opened", recipients.EventTargetBreakageOpened},
		{"target_breakage_closed", recipients.EventTargetBreakageClosed},
		{"target_paused", recipients.EventTargetPaused},
		{"target_resumed", recipients.EventTargetResumed},
		{"target_changed_externally", recipients.EventTargetChangedExternally},
		{"target_missing", recipients.EventTargetMissing},
		{"target_capacity_available", recipients.EventTargetCapacityAvailable},
	}
	for _, tc := range targetCases {
		t.Run(tc.eventType, func(t *testing.T) {
			t.Parallel()
			ev := trainTestEvent(tc.eventType, trainTestPayloadFor(tc.eventType), false)
			got := recipients.FromTrain(ev, recipients.Facts{
				Project:       project,
				Owners:        []session.SessionID{101},
				OpenAssignees: []session.SessionID{102},
			})
			checkLookup(t, got, lookupWant{event: tc.want, recipients: []session.SessionID{101, 102}})
		})
	}
	windowFacts := recipients.Facts{
		Project:       project,
		Owners:        []session.SessionID{101},
		OpenAssignees: []session.SessionID{102},
	}
	t.Run("submit_window_granted queued sends to window session only", func(t *testing.T) {
		t.Parallel()
		ev := trainTestEvent("submit_window_granted", trainTestPayloadFor("submit_window_granted"), false)
		ev.WindowSessionID = 105
		ev.ActorSessionID = 106
		got := recipients.FromTrain(ev, windowFacts)
		checkLookup(t, got, lookupWant{event: recipients.EventSubmitWindowGranted, recipients: []session.SessionID{105}})
	})
	t.Run("submit_window_granted keeps actor matching window session", func(t *testing.T) {
		t.Parallel()
		ev := trainTestEvent("submit_window_granted", trainTestPayloadFor("submit_window_granted"), false)
		ev.WindowSessionID = 105
		ev.ActorSessionID = 105
		got := recipients.FromTrain(ev, windowFacts)
		checkLookup(t, got, lookupWant{event: recipients.EventSubmitWindowGranted, recipients: []session.SessionID{105}})
	})
	t.Run("submit_window_granted queued false produces nothing", func(t *testing.T) {
		t.Parallel()
		payload := train.SubmitWindowGrantedPayload{
			Target: "main", WindowID: 41, Tag: "#41", RequestedBy: "user-a",
			NextBase: trainTestCommit, ExpiresAt: trainTestExpiresAt, Queued: false,
		}
		ev := trainTestEvent("submit_window_granted", payload, false)
		ev.WindowSessionID = 105
		got := recipients.FromTrain(ev, windowFacts)
		checkLookup(t, got)
	})
	t.Run("submit_window_granted zero window session produces nothing", func(t *testing.T) {
		t.Parallel()
		ev := trainTestEvent("submit_window_granted", trainTestPayloadFor("submit_window_granted"), false)
		ev.WindowSessionID = 0
		got := recipients.FromTrain(ev, windowFacts)
		checkLookup(t, got)
	})
	for _, eventType := range []string{"submit_window_claimed", "submit_window_ended"} {
		eventType := eventType
		t.Run(eventType, func(t *testing.T) {
			t.Parallel()
			ev := trainTestEvent(eventType, trainTestPayloadFor(eventType), false)
			ev.WindowSessionID = 105
			got := recipients.FromTrain(ev, windowFacts)
			checkLookup(t, got)
		})
	}
	processTypes := []string{
		"segment_accepted", "segment_retry_requested", "run_started",
		"run_finished", "segment_passed", "segment_landed",
		"not_a_train_event",
	}
	for _, eventType := range processTypes {
		t.Run(eventType, func(t *testing.T) {
			t.Parallel()
			ev := train.SourceEvent{
				ID:      1,
				Project: 1,
				Target:  "main",
				Type:    eventType,
				At:      trainTestAt,
				Payload: json.RawMessage(`{"broken":`),
			}
			got := recipients.FromTrain(ev, recipients.Facts{
				Project:       project,
				Owners:        []session.SessionID{101},
				OpenAssignees: []session.SessionID{102},
				Units:         []ledger.Item{unit},
			})
			checkLookup(t, got)
		})
	}
}

func recoverTrainPanic(fn func()) (recovered any) {
	defer func() { recovered = recover() }()
	fn()
	return nil
}

func checkTrainPanic(t *testing.T, ev train.SourceEvent, payloadName string) {
	t.Helper()
	recovered := recoverTrainPanic(func() {
		recipients.FromTrain(ev, recipients.Facts{
			Owners:        []session.SessionID{101},
			OpenAssignees: []session.SessionID{102},
			Units:         []ledger.Item{{ID: 12, Kind: ledger.KindUnit, Owner: 101}},
		})
	})
	if recovered == nil {
		t.Fatalf("FromTrain(%s) did not panic", ev.Type)
	}
	message := fmt.Sprint(recovered)
	if !strings.Contains(message, ev.Type) {
		t.Errorf("panic message %q does not name event type %q", message, ev.Type)
	}
	if payloadName != "" && !strings.Contains(message, payloadName) {
		t.Errorf("panic message %q does not name payload %q", message, payloadName)
	}
}

// TestFromTrainPayloadDecode checks every payload structure decodes, and bad, null or incomplete payloads panic naming the event type and payload.
func TestFromTrainPayloadDecode(t *testing.T) {
	t.Parallel()
	eventTypes := []struct {
		eventType   string
		payloadName string
		segment     bool
	}{
		{"segment_failed", "SegmentFailedPayload", true},
		{"segment_voided", "SegmentVoidedPayload", true},
		{"segment_blocked", "SegmentBlockedPayload", true},
		{"target_breakage_opened", "TargetBreakageOpenedPayload", false},
		{"target_breakage_closed", "TargetBreakageClosedPayload", false},
		{"target_paused", "TargetPausedPayload", false},
		{"target_resumed", "TargetResumedPayload", false},
		{"target_changed_externally", "TargetChangedExternallyPayload", false},
		{"target_missing", "TargetMissingPayload", false},
		{"target_capacity_available", "TargetCapacityAvailablePayload", false},
		{"submit_window_granted", "SubmitWindowGrantedPayload", false},
	}
	for _, tc := range eventTypes {
		t.Run(tc.eventType, func(t *testing.T) {
			t.Parallel()
			valid := trainTestEvent(tc.eventType, trainTestPayloadFor(tc.eventType), tc.segment)
			if tc.eventType == "submit_window_granted" {
				valid.WindowSessionID = 105
			}
			got := recipients.FromTrain(valid, recipients.Facts{
				Units:         []ledger.Item{{ID: 12, Kind: ledger.KindUnit, Owner: 101, Assignee: 102}},
				Owners:        []session.SessionID{101},
				OpenAssignees: []session.SessionID{102},
			})
			if len(got) != 1 {
				t.Fatalf("valid %s produced %d results, want 1", tc.eventType, len(got))
			}
		})
	}
	for _, tc := range eventTypes {
		t.Run(tc.eventType+" malformed", func(t *testing.T) {
			t.Parallel()
			ev := train.SourceEvent{Type: tc.eventType, Payload: json.RawMessage(`{"broken":`)}
			checkTrainPanic(t, ev, tc.payloadName)
		})
		t.Run(tc.eventType+" null", func(t *testing.T) {
			t.Parallel()
			ev := train.SourceEvent{Type: tc.eventType, Payload: json.RawMessage(`null`)}
			checkTrainPanic(t, ev, tc.payloadName)
		})
		t.Run(tc.eventType+" missing required", func(t *testing.T) {
			t.Parallel()
			ev := train.SourceEvent{Type: tc.eventType, Payload: json.RawMessage(`{}`)}
			checkTrainPanic(t, ev, tc.payloadName)
		})
	}
	t.Run("blocked misses blocked_by", func(t *testing.T) {
		t.Parallel()
		ev := train.SourceEvent{
			Type:    "segment_blocked",
			Payload: json.RawMessage(`{"segment_id":31,"detail":"x"}`),
		}
		checkTrainPanic(t, ev, "SegmentBlockedPayload")
	})
	t.Run("voided misses reason", func(t *testing.T) {
		t.Parallel()
		ev := train.SourceEvent{
			Type: "segment_voided",
			Payload: json.RawMessage(`{"segment_id":31,"branch":"b","head":"h",` +
				`"reason_detail":"","by":"system","next_base":"h"}`),
		}
		checkTrainPanic(t, ev, "SegmentVoidedPayload")
	})
	t.Run("capacity misses capacity", func(t *testing.T) {
		t.Parallel()
		ev := train.SourceEvent{
			Type:    "target_capacity_available",
			Payload: json.RawMessage(`{"target":"main","open":1}`),
		}
		checkTrainPanic(t, ev, "TargetCapacityAvailablePayload")
	})
	t.Run("granted misses queued", func(t *testing.T) {
		t.Parallel()
		ev := train.SourceEvent{
			Type: "submit_window_granted",
			Payload: json.RawMessage(`{"target":"main","window_id":41,"tag":"#41",` +
				`"requested_by":"user-a","next_base":"a1b2c3d","expires_at":"2026-12-26T07:04:05Z"}`),
		}
		checkTrainPanic(t, ev, "SubmitWindowGrantedPayload")
	})
}

// TestFromTrainSegmentRecipients checks unit owners and assignees, submitter session, actor removal, deduplication and ordering.
func TestFromTrainSegmentRecipients(t *testing.T) {
	t.Parallel()
	unitA := ledger.Item{ID: 12, Kind: ledger.KindUnit, Title: "A", Issue: 41, Owner: 101, Assignee: 102}
	unitB := ledger.Item{ID: 13, Kind: ledger.KindUnit, Title: "B", Issue: 42, Owner: 103, Assignee: 104}
	unitShared := ledger.Item{ID: 14, Kind: ledger.KindUnit, Title: "C", Owner: 101, Assignee: 0}
	cases := []struct {
		name    string
		units   []ledger.Item
		session session.SessionID
		actor   session.SessionID
		want    []session.SessionID
	}{
		{"one unit and submitter", []ledger.Item{unitA}, 105, 0, []session.SessionID{101, 102, 105}},
		{"multiple units keep ascending order", []ledger.Item{unitB, unitA}, 105, 0, []session.SessionID{101, 102, 103, 104, 105}},
		{"no unit uses submitter", nil, 105, 0, []session.SessionID{105}},
		{"no unit and no submitter yields nothing", nil, 0, 0, nil},
		{"actor submitter is removed", nil, 105, 105, nil},
		{"actor unit owner is removed", []ledger.Item{unitA}, 105, 101, []session.SessionID{102, 105}},
		{"actor unit assignee is removed", []ledger.Item{unitA}, 105, 102, []session.SessionID{101, 105}},
		{"zero actor removes nobody", []ledger.Item{unitA}, 105, 0, []session.SessionID{101, 102, 105}},
		{"duplicates and shared owners collapse", []ledger.Item{unitA, unitShared, unitShared}, 101, 0, []session.SessionID{101, 102}},
		{"empty after actor removal yields nothing", []ledger.Item{unitShared}, 101, 101, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ev := trainTestEvent("segment_failed", trainTestPayloadFor("segment_failed"), true)
			ev.SegmentSessionID = tc.session
			ev.ActorSessionID = tc.actor
			got := recipients.FromTrain(ev, recipients.Facts{Units: tc.units})
			var wants []lookupWant
			if len(tc.want) > 0 {
				wants = []lookupWant{{event: recipients.EventSegmentFailed, recipients: tc.want}}
			}
			checkLookup(t, got, wants...)
		})
	}
}

// TestFromTrainTargetRecipients checks owner and open assignee merging, actor removal, capacity exceptions and ignored requested_by.
func TestFromTrainTargetRecipients(t *testing.T) {
	t.Parallel()
	facts := recipients.Facts{
		Owners:        []session.SessionID{101, 102, 0, 101, 103},
		OpenAssignees: []session.SessionID{102, 104, 0, 105},
	}
	cases := []struct {
		name      string
		eventType string
		payload   any
		actor     session.SessionID
		want      []session.SessionID
	}{
		{"target_breakage_opened", "target_breakage_opened", trainTestPayloadFor("target_breakage_opened"), 102, []session.SessionID{101, 103, 104, 105}},
		{"target_breakage_closed", "target_breakage_closed", trainTestPayloadFor("target_breakage_closed"), 102, []session.SessionID{101, 103, 104, 105}},
		{"target_paused", "target_paused", train.TargetPausedPayload{Target: "main", Since: trainTestAt, Reason: "x", RequestedBy: "999"}, 102, []session.SessionID{101, 103, 104, 105}},
		{"target_resumed", "target_resumed", train.TargetResumedPayload{Target: "main", Since: trainTestAt, RequestedBy: "999"}, 102, []session.SessionID{101, 103, 104, 105}},
		{"target_changed_externally", "target_changed_externally", trainTestPayloadFor("target_changed_externally"), 102, []session.SessionID{101, 103, 104, 105}},
		{"target_missing", "target_missing", trainTestPayloadFor("target_missing"), 102, []session.SessionID{101, 103, 104, 105}},
		{"target_capacity_available keeps actor", "target_capacity_available", train.TargetCapacityAvailablePayload{Target: "main", Open: 1, Capacity: 2}, 102, []session.SessionID{101, 102, 103, 104, 105}},
		{"zero actor keeps all", "target_paused", trainTestPayloadFor("target_paused"), 0, []session.SessionID{101, 102, 103, 104, 105}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ev := trainTestEvent(tc.eventType, tc.payload, false)
			ev.ActorSessionID = tc.actor
			got := recipients.FromTrain(ev, facts)
			checkLookup(t, got, lookupWant{event: trainTestNotificationName(tc.eventType), recipients: tc.want})
		})
	}
}

func trainTestNotificationName(eventType string) string {
	switch eventType {
	case "target_breakage_opened":
		return recipients.EventTargetBreakageOpened
	case "target_breakage_closed":
		return recipients.EventTargetBreakageClosed
	case "target_paused":
		return recipients.EventTargetPaused
	case "target_resumed":
		return recipients.EventTargetResumed
	case "target_changed_externally":
		return recipients.EventTargetChangedExternally
	case "target_missing":
		return recipients.EventTargetMissing
	case "target_capacity_available":
		return recipients.EventTargetCapacityAvailable
	default:
		panic("unknown target test event " + eventType)
	}
}

// TestFromTrainVoidedUsesSourceColumns checks that segment-voided uses SourceEvent branch and head rather than payload copies.
func TestFromTrainVoidedUsesSourceColumns(t *testing.T) {
	t.Parallel()
	payload := train.SegmentVoidedPayload{
		Target:       "payload-target",
		SegmentID:    31,
		Branch:       "payload-branch",
		Head:         trainTestOldHead2,
		Reason:       "target_changed",
		ReasonDetail: "",
		By:           "system",
		NextBase:     trainTestCommit,
	}
	ev := trainTestEvent("segment_voided", payload, true)
	ev.Target = "main"
	ev.SegmentBranch = "feature/source-branch"
	ev.SegmentHead = trainTestCommit
	ev.SegmentSessionID = 105
	got := recipients.FromTrain(ev, recipients.Facts{})
	if len(got) != 1 {
		t.Fatalf("got %d results, want 1", len(got))
	}
	wantLines := []string{
		"Segment 31 on main voided: target_changed",
		"Branch: feature/source-branch",
		"Head " + trainTestCommit[:7],
	}
	for _, line := range wantLines {
		if !strings.Contains(got[0].Text, line) {
			t.Errorf("text %q lacks %q", got[0].Text, line)
		}
	}
	for _, forbidden := range []string{"payload-target", "payload-branch", trainTestOldHead2[:7]} {
		if strings.Contains(got[0].Text, forbidden) {
			t.Errorf("text %q contains payload value %q", got[0].Text, forbidden)
		}
	}
}

// TestFromTrainEmptyRecipientsNoResult checks empty recipient lists produce no Result and preserve result order.
func TestFromTrainEmptyRecipientsNoResult(t *testing.T) {
	t.Parallel()
	ev := trainTestEvent("segment_failed", trainTestPayloadFor("segment_failed"), true)
	got := recipients.FromTrain(ev, recipients.Facts{})
	if got == nil || len(got) != 0 {
		t.Fatalf("got %#v, want non-nil empty slice", got)
	}
	ev = trainTestEvent("target_paused", trainTestPayloadFor("target_paused"), false)
	got = recipients.FromTrain(ev, recipients.Facts{})
	if got == nil || len(got) != 0 {
		t.Fatalf("got %#v, want non-nil empty slice", got)
	}
}
