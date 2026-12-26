package train

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm"
)

func seedSubmitWindowForTest(t *testing.T, svc *Service, db *gorm.DB, repo string, row submitWindowRow) submitWindowRow {
	t.Helper()
	row.Repo = repo
	if err := svc.store.insertSubmitWindow(db, &row); err != nil {
		t.Fatalf("inserting submit window: %v", err)
	}
	return row
}

func loadSubmitWindowForTest(t *testing.T, db *gorm.DB, id int64) submitWindowRow {
	t.Helper()
	var row submitWindowRow
	if err := db.Table("train_submit_windows").Where("id = ?", id).Take(&row).Error; err != nil {
		t.Fatalf("loading submit window %d: %v", id, err)
	}
	return canonicalSubmitWindow(row)
}

// TestSubmitWindowExpiry checks tick expiry ends a held window at its deadline,
// hands it to the earliest waiter using transaction time, leaves windows whose
// deadline is after the tick read time untouched, and writes nothing without a
// due held window or on an invalid target.
func TestSubmitWindowExpiry(t *testing.T) {
	cases := []struct {
		name string
		test func(t *testing.T)
	}{
		{
			name: "due held window expires and hands over",
			test: func(t *testing.T) {
				env := newTickTestEnv(t)
				env.seedBaselineTarget("main", "target-head", tickTestBase.Add(-2*time.Hour))
				grantedAt := tickTestBase.Add(-time.Hour)
				expiresAt := tickTestBase.Add(-time.Minute)
				segmentID := int64(41)
				held := seedSubmitWindowForTest(t, env.svc, env.db, env.repo, submitWindowRow{
					Target:      "main",
					SessionID:   101,
					Tag:         "a-tag",
					RequestedBy: "alice",
					Segments:    2,
					Submitted:   1,
					State:       string(submitWindowHeld),
					ClaimedAt:   tickTestBase.Add(-2 * time.Hour),
					GrantedAt:   &grantedAt,
					ExpiresAt:   &expiresAt,
					SegmentID:   &segmentID,
				})
				firstWaiter := seedSubmitWindowForTest(t, env.svc, env.db, env.repo, submitWindowRow{
					Target:      "main",
					SessionID:   202,
					Tag:         "b-tag",
					RequestedBy: "bob",
					Segments:    1,
					State:       string(submitWindowWaiting),
					ClaimedAt:   tickTestBase.Add(-30 * time.Minute),
				})
				secondWaiter := seedSubmitWindowForTest(t, env.svc, env.db, env.repo, submitWindowRow{
					Target:      "main",
					SessionID:   303,
					Tag:         "c-tag",
					RequestedBy: "carol",
					Segments:    1,
					State:       string(submitWindowWaiting),
					ClaimedAt:   tickTestBase.Add(-20 * time.Minute),
				})
				env.clk.Advance(3 * time.Minute)
				commitAt := tickTestBase.Add(3 * time.Minute)
				readAt := tickTestBase
				timeout := env.svc.cfg.SubmitWindowTimeout
				wantExpires := commitAt.Add(timeout)
				st := &tickState{Target: env.loadTarget("main"), At: readAt, ObservedAt: readAt}
				actor := env.ensureActor("main")

				if err := stageSubmitWindowExpiry(context.Background(), env.svc, nil, nil, actor, st, readAt, timeout); err != nil {
					t.Fatalf("stageSubmitWindowExpiry: %v", err)
				}

				ended := loadSubmitWindowForTest(t, env.db, held.ID)
				if ended.State != string(submitWindowEnded) || ended.EndReason == nil ||
					*ended.EndReason != string(submitWindowEndReasonExpired) || ended.Submitted != 1 ||
					ended.SegmentID == nil || *ended.SegmentID != segmentID || ended.SessionID != 101 {
					t.Fatalf("expired window row = %+v, want ended/expired with submitted 1 and segment %d", ended, segmentID)
				}
				submitWindowTestAssertTime(t, "expired ended_at", ended.EndedAt, commitAt)

				firstAfter := loadSubmitWindowForTest(t, env.db, firstWaiter.ID)
				if firstAfter.State != string(submitWindowHeld) || firstAfter.SessionID != 202 ||
					firstAfter.Submitted != 0 || firstAfter.SegmentID != nil {
					t.Errorf("first waiter row = %+v, want held window for session 202", firstAfter)
				}
				submitWindowTestAssertTime(t, "first waiter granted_at", firstAfter.GrantedAt, commitAt)
				submitWindowTestAssertTime(t, "first waiter expires_at", firstAfter.ExpiresAt, wantExpires)
				secondAfter := loadSubmitWindowForTest(t, env.db, secondWaiter.ID)
				if secondAfter.State != string(submitWindowWaiting) || secondAfter.GrantedAt != nil || secondAfter.ExpiresAt != nil {
					t.Errorf("second waiter row = %+v, want waiting", secondAfter)
				}

				events := eventMetadataRows(t, env.db, env.repo, "main")
				if len(events) != 2 {
					t.Fatalf("events = %+v, want submit_window_ended then submit_window_granted", events)
				}
				if events[0].Type != eventTypeSubmitWindowEnded || events[1].Type != eventTypeSubmitWindowGranted {
					t.Fatalf("event types = %s/%s, want ended/granted", events[0].Type, events[1].Type)
				}
				for i, ev := range events {
					eventMetadataAssertActor(t, ev, 0)
					submitWindowTestAssertTimeValue(t, "event at", ev.At, commitAt)
					if i == 0 {
						submitWindowTestAssertEventSession(t, ev, 101)
					} else {
						submitWindowTestAssertEventSession(t, ev, 202)
					}
				}
				endedPayload := submitWindowTestEndedPayload(t, events[0])
				if endedPayload.WindowID != held.ID || endedPayload.Tag != "a-tag" || endedPayload.RequestedBy != "alice" ||
					endedPayload.EndReason != string(submitWindowEndReasonExpired) || endedPayload.Segments != 2 ||
					endedPayload.Submitted != 1 || endedPayload.SubmittedSegmentID == nil ||
					*endedPayload.SubmittedSegmentID != segmentID {
					t.Errorf("ended payload = %+v, want expired window %d with submitted 1 of 2 and segment %d",
						endedPayload, held.ID, segmentID)
				}
				grantedPayload := submitWindowTestGrantedPayload(t, events[1])
				if grantedPayload.WindowID != firstWaiter.ID || grantedPayload.Tag != "b-tag" ||
					grantedPayload.RequestedBy != "bob" || grantedPayload.NextBase != "target-head" ||
					!grantedPayload.Queued {
					t.Errorf("granted payload = %+v, want queued grant for waiter %d next_base target-head",
						grantedPayload, firstWaiter.ID)
				}
				submitWindowTestAssertTimeValue(t, "granted payload expires_at", grantedPayload.ExpiresAt, wantExpires)
			},
		},
		{
			name: "expires after tick read time stays held",
			test: func(t *testing.T) {
				env := newTickTestEnv(t)
				env.seedBaselineTarget("main", "target-head", tickTestBase.Add(-2*time.Hour))
				grantedAt := tickTestBase.Add(-11 * time.Minute)
				expiresAt := tickTestBase.Add(6 * time.Minute)
				held := seedSubmitWindowForTest(t, env.svc, env.db, env.repo, submitWindowRow{
					Target:      "main",
					SessionID:   101,
					Tag:         "a-tag",
					RequestedBy: "alice",
					Segments:    2,
					State:       string(submitWindowHeld),
					ClaimedAt:   tickTestBase.Add(-11 * time.Minute),
					GrantedAt:   &grantedAt,
					ExpiresAt:   &expiresAt,
				})
				waiter := seedSubmitWindowForTest(t, env.svc, env.db, env.repo, submitWindowRow{
					Target:      "main",
					SessionID:   202,
					Tag:         "b-tag",
					RequestedBy: "bob",
					Segments:    1,
					State:       string(submitWindowWaiting),
					ClaimedAt:   tickTestBase.Add(-5 * time.Minute),
				})
				env.clk.Advance(10 * time.Minute)
				readAt := tickTestBase.Add(4 * time.Minute)
				st := &tickState{Target: env.loadTarget("main"), At: readAt, ObservedAt: readAt}
				actor := env.ensureActor("main")

				if err := stageSubmitWindowExpiry(context.Background(), env.svc, nil, nil, actor, st, readAt, env.svc.cfg.SubmitWindowTimeout); err != nil {
					t.Fatalf("stageSubmitWindowExpiry: %v", err)
				}

				after := loadSubmitWindowForTest(t, env.db, held.ID)
				if after.State != string(submitWindowHeld) || after.EndedAt != nil || after.EndReason != nil {
					t.Errorf("held window after early read = %+v, want still held", after)
				}
				submitWindowTestAssertTime(t, "held expires_at", after.ExpiresAt, expiresAt)
				waiterAfter := loadSubmitWindowForTest(t, env.db, waiter.ID)
				if waiterAfter.State != string(submitWindowWaiting) || waiterAfter.GrantedAt != nil {
					t.Errorf("waiter after early read = %+v, want waiting", waiterAfter)
				}
				if events := eventMetadataRows(t, env.db, env.repo, "main"); len(events) != 0 {
					t.Errorf("events = %+v, want none", events)
				}
			},
		},
		{
			name: "no held window writes nothing",
			test: func(t *testing.T) {
				env := newTickTestEnv(t)
				env.seedBaselineTarget("main", "target-head", tickTestBase.Add(-2*time.Hour))
				waiter := seedSubmitWindowForTest(t, env.svc, env.db, env.repo, submitWindowRow{
					Target:      "main",
					SessionID:   202,
					Tag:         "b-tag",
					RequestedBy: "bob",
					Segments:    1,
					State:       string(submitWindowWaiting),
					ClaimedAt:   tickTestBase.Add(-5 * time.Minute),
				})
				readAt := tickTestBase
				st := &tickState{Target: env.loadTarget("main"), At: readAt, ObservedAt: readAt}
				actor := env.ensureActor("main")

				if err := stageSubmitWindowExpiry(context.Background(), env.svc, nil, nil, actor, st, readAt, env.svc.cfg.SubmitWindowTimeout); err != nil {
					t.Fatalf("stageSubmitWindowExpiry: %v", err)
				}

				after := loadSubmitWindowForTest(t, env.db, waiter.ID)
				if after.State != string(submitWindowWaiting) || after.GrantedAt != nil || after.ExpiresAt != nil || after.EndedAt != nil {
					t.Errorf("waiting window = %+v, want unchanged", after)
				}
				if events := eventMetadataRows(t, env.db, env.repo, "main"); len(events) != 0 {
					t.Errorf("events = %+v, want none", events)
				}
			},
		},
		{
			name: "invalid target does nothing",
			test: func(t *testing.T) {
				env := newTickTestEnv(t)
				observed := tickTestBase.Add(-2 * time.Hour)
				invalidAt := tickTestBase.Add(-time.Minute)
				env.seedTarget("main", "target-head", "target-head", "target-head", &observed, &invalidAt)
				grantedAt := tickTestBase.Add(-time.Hour)
				expiresAt := tickTestBase.Add(-time.Minute)
				held := seedSubmitWindowForTest(t, env.svc, env.db, env.repo, submitWindowRow{
					Target:      "main",
					SessionID:   101,
					Tag:         "a-tag",
					RequestedBy: "alice",
					Segments:    1,
					State:       string(submitWindowHeld),
					ClaimedAt:   tickTestBase.Add(-time.Hour),
					GrantedAt:   &grantedAt,
					ExpiresAt:   &expiresAt,
				})
				readAt := tickTestBase
				st := &tickState{Target: env.loadTarget("main"), At: readAt, ObservedAt: readAt}
				actor := env.ensureActor("main")

				if err := stageSubmitWindowExpiry(context.Background(), env.svc, nil, nil, actor, st, readAt, env.svc.cfg.SubmitWindowTimeout); err != nil {
					t.Fatalf("stageSubmitWindowExpiry: %v", err)
				}

				after := loadSubmitWindowForTest(t, env.db, held.ID)
				if after.State != string(submitWindowHeld) || after.EndedAt != nil || after.EndReason != nil {
					t.Errorf("invalid target window = %+v, want unchanged", after)
				}
				if events := eventMetadataRows(t, env.db, env.repo, "main"); len(events) != 0 {
					t.Errorf("events = %+v, want none", events)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.test)
	}
}
