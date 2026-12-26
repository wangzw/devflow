package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/train"
)

const (
	trainHandleBranch    = "feature/train"
	trainHandleHead      = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	trainHandleOtherHead = "111111122222223333333444444455555556666666"
)

var trainHandleAt = time.Date(2026, 12, 17, 14, 1, 0, 0, time.FixedZone("CST", 8*3600))

var trainHandleWindowExpiresAt = time.Date(2026, 12, 26, 7, 4, 5, 0, time.UTC)

func trainStringPtr(value string) *string {
	return &value
}

func equalItemIDLists(got, want [][]ledger.ItemID) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !slices.Equal(got[i], want[i]) {
			return false
		}
	}
	return true
}

func (f *handleFixture) runTrain(t *testing.T, ev train.SourceEvent) error {
	t.Helper()
	return f.runTrainMeta(t, ev, storedMetadata{})
}

func (f *handleFixture) runTrainMeta(t *testing.T, ev train.SourceEvent, meta storedMetadata) error {
	t.Helper()
	f.led.resetHandles()
	f.ext.resetHandles()
	return dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		setStoredMetadata(tx, meta)
		handleErr := f.h.trainChange(tx, ev)
		f.requireHandlesInTx(t, tx)
		return handleErr
	})
}

func trainHandlePayload(eventType string) any {
	switch eventType {
	case "segment_failed":
		return train.SegmentFailedPayload{
			SegmentID: 31,
			RunIDs:    []int64{900},
			Failure: train.FailureEvidence{
				Checks: []train.FailureCheck{{
					Check:     "build",
					Tests:     []string{"TestSecret"},
					LogURL:    trainStringPtr("https://logs.example/secret"),
					Job:       trainStringPtr("secret-job"),
					TargetURL: trainStringPtr("https://github.com/example/app/runs/1"),
				}},
				DiffFiles:     []string{"secret.go"},
				DiffFileCount: 1,
				Attempts:      2,
			},
		}
	case "segment_voided":
		return train.SegmentVoidedPayload{
			SegmentID:    31,
			Branch:       "payload-branch",
			Head:         trainHandleOtherHead,
			Reason:       "timeout",
			ReasonDetail: "detail text",
			By:           "system",
			NextBase:     trainHandleHead,
		}
	case "segment_blocked":
		return train.SegmentBlockedPayload{
			SegmentID: 31,
			BlockedBy: "branch_protected",
			Detail:    "protected branch",
		}
	case "target_breakage_opened":
		return train.TargetBreakageOpenedPayload{
			Target: "main",
			Since:  trainHandleAt,
			Failing: []train.FailureCheck{
				{Check: "build", Tests: []string{"TestSecret"}, LogURL: trainStringPtr("https://logs.example/secret")},
				{Check: "lint"},
			},
			LastPassed: trainHandleHead,
		}
	case "target_breakage_closed":
		return train.TargetBreakageClosedPayload{
			Target:   "main",
			Since:    trainHandleAt,
			ClosedAt: trainHandleAt,
			FixedBy:  train.FixedBy{SegmentID: 35, Head: trainHandleHead},
		}
	case "target_paused":
		return train.TargetPausedPayload{
			Target:      "main",
			Since:       trainHandleAt,
			Reason:      "maintenance",
			RequestedBy: "user-a",
		}
	case "target_resumed":
		return train.TargetResumedPayload{
			Target:      "main",
			Since:       trainHandleAt,
			Reason:      "done",
			RequestedBy: "user-a",
		}
	case "target_changed_externally":
		return train.TargetChangedExternallyPayload{
			Target:         "main",
			PreviousHead:   trainHandleOtherHead,
			NewHead:        trainHandleHead,
			VoidedSegments: []int64{31, 32},
		}
	case "target_missing":
		return train.TargetMissingPayload{
			Target:         "main",
			LastHead:       trainHandleOtherHead,
			VoidedSegments: []int64{31},
		}
	case "target_capacity_available":
		return train.TargetCapacityAvailablePayload{
			Target:   "main",
			Open:     2,
			Capacity: 4,
		}
	case "submit_window_granted":
		return train.SubmitWindowGrantedPayload{
			Target:      "main",
			WindowID:    41,
			Tag:         "#41",
			RequestedBy: "user-a",
			NextBase:    trainHandleHead,
			ExpiresAt:   trainHandleWindowExpiresAt,
			Queued:      true,
		}
	default:
		panic("unknown train handle test event type " + eventType)
	}
}

func trainHandleNoticeData(t *testing.T, item *ledger.Item, meta storedTrainMetadata, delayed bool) string {
	t.Helper()
	raw, err := json.Marshal(struct {
		Project string `json:"project,omitempty"`
		Item    *struct {
			Kind   ledger.Kind `json:"kind"`
			Title  string      `json:"title"`
			Issue  string      `json:"issue,omitempty"`
			Status string      `json:"status"`
		} `json:"item,omitempty"`
		Train   *storedTrainMetadata `json:"train,omitempty"`
		Delayed bool                 `json:"delayed,omitempty"`
	}{
		Project: "example/app",
		Train:   &meta,
		Delayed: delayed,
	})
	if err != nil {
		t.Fatalf("marshal expected data: %v", err)
	}
	if item == nil {
		return string(raw)
	}
	return encodeExpectedTrainItemData(t, item, meta, delayed)
}

func encodeExpectedTrainItemData(t *testing.T, item *ledger.Item, meta storedTrainMetadata, delayed bool) string {
	t.Helper()
	raw, err := json.Marshal(struct {
		Project string `json:"project,omitempty"`
		Item    struct {
			Kind   ledger.Kind `json:"kind"`
			Title  string      `json:"title"`
			Issue  string      `json:"issue,omitempty"`
			Status string      `json:"status"`
		} `json:"item"`
		Train   *storedTrainMetadata `json:"train,omitempty"`
		Delayed bool                 `json:"delayed,omitempty"`
	}{
		Project: "example/app",
		Item: struct {
			Kind   ledger.Kind `json:"kind"`
			Title  string      `json:"title"`
			Issue  string      `json:"issue,omitempty"`
			Status string      `json:"status"`
		}{
			Kind:   item.Kind,
			Title:  item.Title,
			Issue:  fmt.Sprintf("example/app#%d", item.Issue),
			Status: item.Status.Label(),
		},
		Train:   &meta,
		Delayed: delayed,
	})
	if err != nil {
		t.Fatalf("marshal expected data: %v", err)
	}
	return string(raw)
}

func trainHandleUnit(id ledger.ItemID, issue int, title string, owner, assignee session.SessionID) ledger.Item {
	return ledger.Item{
		ID:       id,
		Parent:   9,
		Project:  2,
		Kind:     ledger.KindUnit,
		Title:    title,
		Issue:    issue,
		Owner:    owner,
		Assignee: assignee,
		Status:   ledger.EventApproved,
	}
}

func trainHandleSegmentEvent(t *testing.T, eventType string, actor session.SessionID) train.SourceEvent {
	t.Helper()
	return train.SourceEvent{
		ID:               71,
		Project:          2,
		Target:           "main",
		Type:             eventType,
		At:               trainHandleAt,
		Payload:          handleData(t, trainHandlePayload(eventType)),
		SegmentID:        31,
		SegmentBranch:    trainHandleBranch,
		SegmentHead:      trainHandleHead,
		SegmentSessionID: 50,
		ActorSessionID:   actor,
	}
}

func trainHandleTargetEvent(t *testing.T, eventType string, actor session.SessionID) train.SourceEvent {
	t.Helper()
	return train.SourceEvent{
		ID:             71,
		Project:        2,
		Target:         "main",
		Type:           eventType,
		At:             trainHandleAt,
		Payload:        handleData(t, trainHandlePayload(eventType)),
		ActorSessionID: actor,
	}
}

func trainHandleWindowEvent(t *testing.T, eventType string, actor session.SessionID) train.SourceEvent {
	t.Helper()
	return train.SourceEvent{
		ID:              71,
		Project:         2,
		Target:          "main",
		Type:            eventType,
		At:              trainHandleAt,
		Payload:         handleData(t, trainHandlePayload(eventType)),
		WindowSessionID: 50,
		ActorSessionID:  actor,
	}
}

// TestHandleTrainNotifications checks each of the eleven train notification
// events saves its event, body, recipients, time, project and train metadata.
func TestHandleTrainNotifications(t *testing.T) {
	t.Parallel()
	item := trainHandleUnit(12, 41, "First unit", 30, 40)
	cases := []struct {
		eventType      string
		wantEvent      string
		segment        bool
		window         bool
		wantText       string
		wantRecipients []session.SessionID
	}{
		{
			eventType: "segment_failed",
			wantEvent: recipients.EventSegmentFailed,
			segment:   true,
			wantText: "Segment 31 on main failed checks\n" +
				"Unit: Unit 12 (example/app#41 First unit)\n" +
				"Branch: " + trainHandleBranch + "\n" +
				"Head a1b2c3d",
			wantRecipients: []session.SessionID{30, 40, 50},
		},
		{
			eventType: "segment_voided",
			wantEvent: recipients.EventSegmentVoided,
			segment:   true,
			wantText: "Segment 31 on main voided: timeout\n" +
				"Detail: detail text\n" +
				"Unit: Unit 12 (example/app#41 First unit)\n" +
				"Branch: " + trainHandleBranch + "\n" +
				"Head a1b2c3d",
			wantRecipients: []session.SessionID{30, 40, 50},
		},
		{
			eventType: "segment_blocked",
			wantEvent: recipients.EventSegmentBlocked,
			segment:   true,
			wantText: "Segment 31 on main blocked: branch_protected\n" +
				"Detail: protected branch\n" +
				"Unit: Unit 12 (example/app#41 First unit)\n" +
				"Branch: " + trainHandleBranch + "\n" +
				"Head a1b2c3d",
			wantRecipients: []session.SessionID{30, 40, 50},
		},
		{
			eventType:      "target_breakage_opened",
			wantEvent:      recipients.EventTargetBreakageOpened,
			wantText:       "Target main is broken\nFailing: build, lint\nLast passed a1b2c3d",
			wantRecipients: []session.SessionID{10, 20},
		},
		{
			eventType:      "target_breakage_closed",
			wantEvent:      recipients.EventTargetBreakageClosed,
			wantText:       "Target main is no longer broken\nFixed by segment 35, head a1b2c3d",
			wantRecipients: []session.SessionID{10, 20},
		},
		{
			eventType:      "target_paused",
			wantEvent:      recipients.EventTargetPaused,
			wantText:       "Target main paused\nReason: maintenance\nRequested by: user-a",
			wantRecipients: []session.SessionID{10, 20},
		},
		{
			eventType:      "target_resumed",
			wantEvent:      recipients.EventTargetResumed,
			wantText:       "Target main resumed\nReason: done\nRequested by: user-a",
			wantRecipients: []session.SessionID{10, 20},
		},
		{
			eventType: "target_changed_externally",
			wantEvent: recipients.EventTargetChangedExternally,
			wantText: "Target main changed outside the merge train\n" +
				"From 1111111 to a1b2c3d\n" +
				"Voided segments: 31, 32",
			wantRecipients: []session.SessionID{10, 20},
		},
		{
			eventType:      "target_missing",
			wantEvent:      recipients.EventTargetMissing,
			wantText:       "Target main no longer exists\nLast head 1111111\nVoided segments: 31",
			wantRecipients: []session.SessionID{10, 20},
		},
		{
			eventType:      "target_capacity_available",
			wantEvent:      recipients.EventTargetCapacityAvailable,
			wantText:       "Target main has free capacity again\nOpen segments: 2 of 4",
			wantRecipients: []session.SessionID{10, 20, 30},
		},
		{
			eventType: "submit_window_granted",
			wantEvent: recipients.EventSubmitWindowGranted,
			window:    true,
			wantText: "Submit window on main granted\n" +
				"Tag: #41\n" +
				"Next base a1b2c3d\n" +
				"Expires at " + clock.Local(trainHandleWindowExpiresAt).Format(time.RFC3339),
			wantRecipients: []session.SessionID{50},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.eventType, func(t *testing.T) {
			t.Parallel()
			f := newHandleFixture(t)
			f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
			f.led.putItem(item)
			var ev train.SourceEvent
			wantItem := ledger.ItemID(0)
			actor := session.SessionID(30)
			switch {
			case tc.segment:
				f.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, item.ID)
				ev = trainHandleSegmentEvent(t, tc.eventType, 60)
				wantItem = item.ID
			case tc.window:
				f.led.putOwners(2, 30, 10)
				f.led.putOpenAssignees(2, 20, 30)
				ev = trainHandleWindowEvent(t, tc.eventType, 60)
			default:
				f.led.putOwners(2, 30, 10)
				f.led.putOpenAssignees(2, 20, 30)
				ev = trainHandleTargetEvent(t, tc.eventType, actor)
			}
			if err := f.runTrain(t, ev); err != nil {
				t.Fatalf("trainChange: %v", err)
			}
			if tc.segment {
				if got, want := f.led.segmentUnitsQueries(), []segmentKey{{
					project: 2, branch: trainHandleBranch, commit: trainHandleHead,
				}}; !slices.Equal(got, want) {
					t.Errorf("UnitsOfSegment calls = %+v, want %+v", got, want)
				}
				if got, want := f.led.getManyKeys(), [][]ledger.ItemID{{12}}; !equalItemIDLists(got, want) {
					t.Errorf("GetMany calls = %+v, want %+v", got, want)
				}
				if got := f.led.ownersCount(); got != 0 {
					t.Errorf("Owners calls = %d, want 0", got)
				}
				if got := f.led.openAssigneesCount(); got != 0 {
					t.Errorf("OpenUnitAssignees calls = %d, want 0", got)
				}
			} else {
				if got := f.led.segmentUnitsQueries(); len(got) != 0 {
					t.Errorf("UnitsOfSegment calls = %+v, want none", got)
				}
				if got := f.led.getManyKeys(); len(got) != 0 {
					t.Errorf("GetMany calls = %+v, want none", got)
				}
				wantOwnerCalls, wantOpenAssigneeCalls := 1, 1
				if tc.window {
					wantOwnerCalls, wantOpenAssigneeCalls = 0, 0
				}
				if got := f.led.ownersCount(); got != wantOwnerCalls {
					t.Errorf("Owners calls = %d, want %d", got, wantOwnerCalls)
				}
				if got := f.led.openAssigneesCount(); got != wantOpenAssigneeCalls {
					t.Errorf("OpenUnitAssignees calls = %d, want %d", got, wantOpenAssigneeCalls)
				}
			}
			var wantItemPtr *ledger.Item
			if tc.segment {
				wantItemPtr = &item
			}
			meta := storedTrainMetadata{Target: "main", EventID: 71}
			if tc.segment {
				meta.SegmentID = 31
			}
			f.requireNotices(t, expectedNotice{
				Event:      tc.wantEvent,
				Project:    2,
				Item:       wantItem,
				At:         trainHandleAt,
				Text:       tc.wantText,
				Recipients: tc.wantRecipients,
				Data:       trainHandleNoticeData(t, wantItemPtr, meta, false),
			})
			requireFactOnlyText(t, tc.wantText)
			row := f.storedNotices(t)[0]
			for _, forbidden := range []string{"TestSecret", "secret.go", "logs.example", "secret-job", "payload-branch"} {
				if strings.Contains(row.Text, forbidden) || strings.Contains(row.Data, forbidden) {
					t.Errorf("notification leaks %q: text %q data %s", forbidden, row.Text, row.Data)
				}
			}
			if tc.segment && strings.Contains(row.Text, "1111111") {
				t.Errorf("segment notification used payload head instead of internal head: %q", row.Text)
			}
		})
	}
}

// TestHandleTrainSegmentItemSelection checks single, multiple and zero unit
// selection, fallback to the segment session and actor exclusion.
func TestHandleTrainSegmentItemSelection(t *testing.T) {
	t.Parallel()
	t.Run("multiple units keep IDs order and clear item", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		first := trainHandleUnit(12, 41, "First unit", 30, 40)
		second := trainHandleUnit(13, 42, "Second unit", 31, 41)
		f.led.putItem(first)
		f.led.putItem(second)
		f.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, first.ID, second.ID)
		ev := trainHandleSegmentEvent(t, "segment_failed", 0)
		if err := f.runTrain(t, ev); err != nil {
			t.Fatalf("trainChange: %v", err)
		}
		if got, want := f.led.getManyKeys(), [][]ledger.ItemID{{12, 13}}; !equalItemIDLists(got, want) {
			t.Errorf("GetMany calls = %+v, want %+v", got, want)
		}
		wantText := "Segment 31 on main failed checks\n" +
			"Unit: Unit 12 (example/app#41 First unit)\n" +
			"Unit: Unit 13 (example/app#42 Second unit)\n" +
			"Branch: " + trainHandleBranch + "\n" +
			"Head a1b2c3d"
		meta := storedTrainMetadata{Target: "main", EventID: 71, SegmentID: 31}
		f.requireNotices(t, expectedNotice{
			Event:      recipients.EventSegmentFailed,
			Project:    2,
			Item:       0,
			At:         trainHandleAt,
			Text:       wantText,
			Recipients: []session.SessionID{30, 31, 40, 41, 50},
			Data:       trainHandleNoticeData(t, nil, meta, false),
		})
	})

	t.Run("no units uses segment session only", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		ev := trainHandleSegmentEvent(t, "segment_blocked", 0)
		if err := f.runTrain(t, ev); err != nil {
			t.Fatalf("trainChange: %v", err)
		}
		if got := f.led.getManyKeys(); len(got) != 0 {
			t.Errorf("GetMany calls = %+v, want none", got)
		}
		wantText := "Segment 31 on main blocked: branch_protected\n" +
			"Detail: protected branch\n" +
			"Branch: " + trainHandleBranch + "\n" +
			"Head a1b2c3d"
		meta := storedTrainMetadata{Target: "main", EventID: 71, SegmentID: 31}
		f.requireNotices(t, expectedNotice{
			Event:      recipients.EventSegmentBlocked,
			Project:    2,
			Item:       0,
			At:         trainHandleAt,
			Text:       wantText,
			Recipients: []session.SessionID{50},
			Data:       trainHandleNoticeData(t, nil, meta, false),
		})
	})

	t.Run("no units and no session saves nothing", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		ev := trainHandleSegmentEvent(t, "segment_failed", 0)
		ev.SegmentSessionID = 0
		if err := f.runTrain(t, ev); err != nil {
			t.Fatalf("trainChange: %v", err)
		}
		if got := f.led.segmentUnitsQueries(); len(got) != 1 {
			t.Errorf("UnitsOfSegment calls = %+v, want once", got)
		}
		if got := f.led.getManyKeys(); len(got) != 0 {
			t.Errorf("GetMany calls = %+v, want none", got)
		}
		f.requireNotices(t)
	})

	t.Run("actor matching segment session is excluded", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := trainHandleUnit(12, 41, "First unit", 30, 40)
		f.led.putItem(item)
		f.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, item.ID)
		ev := trainHandleSegmentEvent(t, "segment_failed", 50)
		if err := f.runTrain(t, ev); err != nil {
			t.Fatalf("trainChange: %v", err)
		}
		meta := storedTrainMetadata{Target: "main", EventID: 71, SegmentID: 31}
		f.requireNotices(t, expectedNotice{
			Event:      recipients.EventSegmentFailed,
			Project:    2,
			Item:       item.ID,
			At:         trainHandleAt,
			Text:       "Segment 31 on main failed checks\nUnit: Unit 12 (example/app#41 First unit)\nBranch: " + trainHandleBranch + "\nHead a1b2c3d",
			Recipients: []session.SessionID{30, 40},
			Data:       trainHandleNoticeData(t, &item, meta, false),
		})
	})

	t.Run("actor matching unit owner is excluded", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := trainHandleUnit(12, 41, "First unit", 30, 40)
		f.led.putItem(item)
		f.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, item.ID)
		ev := trainHandleSegmentEvent(t, "segment_failed", 30)
		if err := f.runTrain(t, ev); err != nil {
			t.Fatalf("trainChange: %v", err)
		}
		meta := storedTrainMetadata{Target: "main", EventID: 71, SegmentID: 31}
		f.requireNotices(t, expectedNotice{
			Event:      recipients.EventSegmentFailed,
			Project:    2,
			Item:       item.ID,
			At:         trainHandleAt,
			Text:       "Segment 31 on main failed checks\nUnit: Unit 12 (example/app#41 First unit)\nBranch: " + trainHandleBranch + "\nHead a1b2c3d",
			Recipients: []session.SessionID{40, 50},
			Data:       trainHandleNoticeData(t, &item, meta, false),
		})
	})
}

// TestHandleTrainTargetRecipients checks target notifications combine owners
// and open unit assignees, exclude a non-zero actor except for capacity, and
// keep everyone when the actor is zero.
func TestHandleTrainTargetRecipients(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		eventType  string
		wantEvent  string
		owners     []session.SessionID
		open       []session.SessionID
		actor      session.SessionID
		want       []session.SessionID
		wantNotice bool
	}{
		{
			name:       "dedupe owners and open assignees excluding actor",
			eventType:  "target_paused",
			wantEvent:  recipients.EventTargetPaused,
			owners:     []session.SessionID{30, 10, 30},
			open:       []session.SessionID{20, 10, 30},
			actor:      30,
			want:       []session.SessionID{10, 20},
			wantNotice: true,
		},
		{
			name:       "capacity keeps actor",
			eventType:  "target_capacity_available",
			wantEvent:  recipients.EventTargetCapacityAvailable,
			owners:     []session.SessionID{30, 10},
			open:       []session.SessionID{20, 30},
			actor:      30,
			want:       []session.SessionID{10, 20, 30},
			wantNotice: true,
		},
		{
			name:       "zero actor excludes nobody",
			eventType:  "target_missing",
			wantEvent:  recipients.EventTargetMissing,
			owners:     []session.SessionID{30, 10},
			open:       []session.SessionID{20, 30},
			actor:      0,
			want:       []session.SessionID{10, 20, 30},
			wantNotice: true,
		},
		{
			name:       "actor excluded leaves no recipients",
			eventType:  "target_paused",
			wantEvent:  recipients.EventTargetPaused,
			owners:     []session.SessionID{30, 0},
			open:       []session.SessionID{30},
			actor:      30,
			want:       nil,
			wantNotice: false,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHandleFixture(t)
			f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
			f.led.putOwners(2, tc.owners...)
			f.led.putOpenAssignees(2, tc.open...)
			ev := trainHandleTargetEvent(t, tc.eventType, tc.actor)
			if err := f.runTrain(t, ev); err != nil {
				t.Fatalf("trainChange: %v", err)
			}
			if got := f.led.ownersCount(); got != 1 {
				t.Errorf("Owners calls = %d, want 1", got)
			}
			if got := f.led.openAssigneesCount(); got != 1 {
				t.Errorf("OpenUnitAssignees calls = %d, want 1", got)
			}
			if !tc.wantNotice {
				f.requireNotices(t)
				return
			}
			wantText := "Target main paused\nReason: maintenance\nRequested by: user-a"
			if tc.eventType == "target_capacity_available" {
				wantText = "Target main has free capacity again\nOpen segments: 2 of 4"
			}
			if tc.eventType == "target_missing" {
				wantText = "Target main no longer exists\nLast head 1111111\nVoided segments: 31"
			}
			f.requireNotices(t, expectedNotice{
				Event:      tc.wantEvent,
				Project:    2,
				Item:       0,
				At:         trainHandleAt,
				Text:       wantText,
				Recipients: tc.want,
				Data:       trainHandleNoticeData(t, nil, storedTrainMetadata{Target: "main", EventID: 71}, false),
			})
		})
	}
}

// TestHandleTrainSkipsProcessAndUnknown checks process, landing and unknown train
// events query nothing, save nothing and take no notification numbers.
func TestHandleTrainSkipsProcessAndUnknown(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.failAll(errors.New("process event must not query"))
	events := []train.SourceEvent{
		{ID: 1, Project: 2, Target: "main", Type: "segment_accepted", Payload: json.RawMessage(`{`)},
		{ID: 2, Project: 2, Target: "main", Type: "segment_retry_requested", Payload: json.RawMessage(`{`)},
		{ID: 3, Project: 2, Target: "main", Type: "run_started", Payload: json.RawMessage(`{`)},
		{ID: 4, Project: 2, Target: "main", Type: "run_finished", Payload: json.RawMessage(`{`)},
		{ID: 5, Project: 2, Target: "main", Type: "segment_passed", Payload: json.RawMessage(`{`)},
		{ID: 6, Project: 2, Target: "main", Type: "segment_landed", Payload: json.RawMessage(`{`)},
		{ID: 7, Project: 2, Target: "main", Type: "not_a_train_event", Payload: json.RawMessage(`{`)},
		{ID: 8, Project: 2, Target: "main", Type: "", Payload: json.RawMessage(`{`)},
	}
	for _, ev := range events {
		if err := f.runTrain(t, ev); err != nil {
			t.Errorf("trainChange(%q): %v", ev.Type, err)
		}
	}
	if got := f.ext.getCount(); got != 0 {
		t.Errorf("external.Get calls = %d, want 0", got)
	}
	if got := f.ext.handlesSnapshot(); len(got) != 0 {
		t.Errorf("external handles = %+v, want none", got)
	}
	if got := f.led.segmentUnitsQueries(); len(got) != 0 {
		t.Errorf("UnitsOfSegment calls = %+v, want none", got)
	}
	if got := f.led.getManyKeys(); len(got) != 0 {
		t.Errorf("GetMany calls = %+v, want none", got)
	}
	if got := f.led.ownersCount(); got != 0 {
		t.Errorf("Owners calls = %d, want 0", got)
	}
	if got := f.led.openAssigneesCount(); got != 0 {
		t.Errorf("OpenUnitAssignees calls = %d, want 0", got)
	}
	if got := f.led.handlesSnapshot(); len(got) != 0 {
		t.Errorf("ledger handles = %+v, want none", got)
	}
	f.requireNotices(t)

	f.ext.setGetErr(nil)
	f.led.setAllErrors(nil)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	f.led.putOpenAssignees(2, 20)
	ev := trainHandleTargetEvent(t, "target_paused", 0)
	if err := f.runTrain(t, ev); err != nil {
		t.Fatalf("valid trainChange after skipped events: %v", err)
	}
	rows := f.storedNotices(t)
	if len(rows) != 1 || rows[0].Number != 1 {
		t.Fatalf("notifications after skipped events = %+v, want one with number 1", rows)
	}
}

// TestHandleTrainLowerErrors checks lower-layer errors are returned unchanged
// without saving a notification or changing the database.
func TestHandleTrainLowerErrors(t *testing.T) {
	t.Parallel()
	item := trainHandleUnit(12, 41, "First unit", 30, 40)
	segmentEv := func(t *testing.T) train.SourceEvent {
		return trainHandleSegmentEvent(t, "segment_failed", 0)
	}
	targetEv := func(t *testing.T) train.SourceEvent {
		return trainHandleTargetEvent(t, "target_paused", 0)
	}
	cases := []struct {
		name    string
		event   func(*testing.T) train.SourceEvent
		prepare func(t *testing.T, f *handleFixture, sentinel error)
	}{
		{
			name:  "external.Get",
			event: segmentEv,
			prepare: func(t *testing.T, f *handleFixture, sentinel error) {
				f.ext.setGetErr(sentinel)
			},
		},
		{
			name:  "UnitsOfSegment",
			event: segmentEv,
			prepare: func(t *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.setSegmentUnitsErr(sentinel)
			},
		},
		{
			name:  "GetMany",
			event: segmentEv,
			prepare: func(t *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, item.ID)
				f.led.setGetManyErr(sentinel)
			},
		},
		{
			name:  "Owners",
			event: targetEv,
			prepare: func(t *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.setOwnersErr(sentinel)
			},
		},
		{
			name:  "OpenUnitAssignees",
			event: targetEv,
			prepare: func(t *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.putOwners(2, 30)
				f.led.setOpenAssigneesErr(sentinel)
			},
		},
		{
			name:  "publish item lookup",
			event: segmentEv,
			prepare: func(t *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.putItem(item)
				f.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, item.ID)
				f.led.setGetErr(sentinel)
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHandleFixture(t)
			sentinel := errors.New("lower layer failed")
			tc.prepare(t, f, sentinel)
			ev := tc.event(t)
			before := dbtest.Dump(t, f.db)
			err := f.runTrain(t, ev)
			if !errors.Is(err, sentinel) {
				t.Errorf("trainChange error = %v, want it to wrap %v", err, sentinel)
			}
			if after := dbtest.Dump(t, f.db); after != before {
				t.Errorf("failed trainChange changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
			}
			f.requireNotices(t)
		})
	}
}

// TestHandleTrainUsesCallerTransaction checks the train handler queries and
// saves through the caller's transaction and rollback leaves no notification.
func TestHandleTrainUsesCallerTransaction(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := trainHandleUnit(12, 41, "First unit", 30, 40)
	f.led.putItem(item)
	f.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, item.ID)
	ev := trainHandleSegmentEvent(t, "segment_failed", 0)
	before := dbtest.Dump(t, f.db)
	rollback := errors.New("caller rolled back")
	f.led.resetHandles()
	f.ext.resetHandles()
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := f.h.trainChange(tx, ev); err != nil {
			return err
		}
		f.requireHandlesInTx(t, tx)
		var notifications, rowRecipients int
		if err := tx.Raw("SELECT count(*) FROM notifications").Scan(&notifications).Error; err != nil {
			return err
		}
		if err := tx.Raw("SELECT count(*) FROM notification_recipients").Scan(&rowRecipients).Error; err != nil {
			return err
		}
		if notifications != 1 || rowRecipients != 3 {
			return errors.New("inside transaction counts are not 1 notification and 3 recipients")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("transaction error = %v, want %v", err, rollback)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("rollback left data behind:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	f.requireNotices(t)

	if err := f.runTrain(t, ev); err != nil {
		t.Fatalf("trainChange after rollback: %v", err)
	}
	rows := f.storedNotices(t)
	if len(rows) != 1 || rows[0].Number != 1 {
		t.Fatalf("notification after rollback = %+v, want number 1", rows)
	}
}

// TestHandleTrainDelayedMetadataAndRollback checks delayed metadata combines
// with train metadata on retry, and failed or rolled-back saves leave nothing.
func TestHandleTrainDelayedMetadataAndRollback(t *testing.T) {
	t.Parallel()
	meta := storedTrainMetadata{Target: "main", EventID: 71}

	t.Run("delayed and train metadata are saved together", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putOpenAssignees(2, 20)
		ev := trainHandleTargetEvent(t, "target_paused", 0)
		if err := f.runTrainMeta(t, ev, storedMetadata{Delayed: true}); err != nil {
			t.Fatalf("trainChange: %v", err)
		}
		f.requireNotices(t, expectedNotice{
			Event:      recipients.EventTargetPaused,
			Project:    2,
			Item:       0,
			At:         trainHandleAt,
			Text:       "Target main paused\nReason: maintenance\nRequested by: user-a",
			Recipients: []session.SessionID{20},
			Data:       trainHandleNoticeData(t, nil, meta, true),
		})
	})

	t.Run("publish failure leaves no partial notification", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := trainHandleUnit(12, 41, "First unit", 30, 40)
		f.led.putItem(item)
		f.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, item.ID)
		sentinel := errors.New("ledger item lookup failed")
		f.led.setGetErr(sentinel)
		ev := trainHandleSegmentEvent(t, "segment_failed", 0)
		before := dbtest.Dump(t, f.db)
		err := f.runTrainMeta(t, ev, storedMetadata{Delayed: true})
		if !errors.Is(err, sentinel) {
			t.Fatalf("trainChange error = %v, want %v", err, sentinel)
		}
		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("failed delayed trainChange changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		f.requireNotices(t)
	})

	t.Run("caller rollback with delayed metadata leaves nothing", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := trainHandleUnit(12, 41, "First unit", 30, 40)
		f.led.putItem(item)
		f.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, item.ID)
		ev := trainHandleSegmentEvent(t, "segment_failed", 0)
		before := dbtest.Dump(t, f.db)
		rollback := errors.New("caller rolled back")
		err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			setStoredMetadata(tx, storedMetadata{Delayed: true})
			if err := f.h.trainChange(tx, ev); err != nil {
				return err
			}
			var data string
			if err := tx.Raw("SELECT data FROM notifications").Scan(&data).Error; err != nil {
				return err
			}
			wantData := trainHandleNoticeData(t, &item, storedTrainMetadata{Target: "main", EventID: 71, SegmentID: 31}, true)
			if data != wantData {
				return errors.New("inside transaction data does not contain train and delayed metadata")
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("transaction error = %v, want %v", err, rollback)
		}
		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("rollback left delayed data behind:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		f.requireNotices(t)
	})
}
