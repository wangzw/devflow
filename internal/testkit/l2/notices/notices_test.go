package notices

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestNoticeList checks the notify.list requirements; each subtest uses its own
// recipient and item titles and does not depend on order.
func TestNoticeList(t *testing.T) {
	h, architect, commit := setupNotificationHarness(t)

	t.Run("REQ-notice-001-030", func(t *testing.T) {
		const recipient = "engineer-1-001"
		engineer := h.Session(project, recipient)
		startClock := h.Clock().Now()

		_, body, page := notifyRaw(t, engineer, nil)
		requireEmptyNoticeBody(t, body)
		if len(page.Notifications) != 0 || page.Last != nil || page.More != nil {
			t.Fatalf("initial notify.list = %+v, want only empty notifications", page)
		}

		ids := createAndLand(t, architect, recipient, []string{"landed unit 001"}, commit)
		h.Settle()

		_, body, page = notifyRaw(t, engineer, nil)
		requireNoticeBody(t, body)
		notice := requireOneNotification(t, page, 0, "unit-landed", ids[0], recipient)
		if notice.Text == "" {
			t.Fatal("notification text is empty")
		}

		after := notice.Number
		_, body, page = notifyRaw(t, engineer, &after)
		requireEmptyNoticeBody(t, body)
		if len(page.Notifications) != 0 || page.Last != nil || page.More != nil {
			t.Fatalf("notify.list after %d = %+v, want only empty notifications", after, page)
		}
		if !h.Clock().Now().Equal(startClock) {
			t.Fatalf("manual clock moved from %v to %v", startClock, h.Clock().Now())
		}
	})

	t.Run("REQ-notice-025-026", func(t *testing.T) {
		const recipient = "engineer-1-025"
		engineer := h.Session(project, recipient)
		ids := createAndLand(t, architect, recipient, []string{"notice 025 a", "notice 025 b", "notice 025 c"}, commit)
		h.Settle()

		all := listNotifications(t, engineer, nil)
		if len(all.Notifications) != 3 {
			t.Fatalf("notify.list without after returned %d notifications, want 3", len(all.Notifications))
		}
		first := all.Notifications[0].Number
		for i, notice := range all.Notifications {
			if notice.Number != first+int64(i) || notice.Event != "unit-landed" {
				t.Fatalf("notification %d = %+v, want number %d unit-landed", i, notice, first+int64(i))
			}
			if notice.Item == nil || notice.Item.ID != ids[i] {
				t.Fatalf("notification %d item = %+v, want item %d", i, notice.Item, ids[i])
			}
			if len(notice.Recipients) != 1 || notice.Recipients[0] != recipient {
				t.Fatalf("notification %d recipients = %v, want [%s]", i, notice.Recipients, recipient)
			}
		}
		if all.Last == nil || *all.Last != first+2 || all.More == nil || *all.More {
			t.Fatalf("notify.list all last=%v more=%v, want %d and false", all.Last, all.More, first+2)
		}

		afterFirst := first
		rest := listNotifications(t, engineer, &afterFirst)
		if len(rest.Notifications) != 2 ||
			rest.Notifications[0].Number != first+1 ||
			rest.Notifications[1].Number != first+2 {
			t.Fatalf("notify.list after %d = %+v, want numbers %d and %d",
				first, rest.Notifications, first+1, first+2)
		}
		if rest.Last == nil || *rest.Last != first+2 || rest.More == nil || *rest.More {
			t.Fatalf("notify.list after %d last=%v more=%v, want %d and false",
				first, rest.Last, rest.More, first+2)
		}

		afterMax := first + 99
		beyond := listNotifications(t, engineer, &afterMax)
		if len(beyond.Notifications) != 3 {
			t.Fatalf("notify.list after %d returned %d notifications, want all 3", afterMax, len(beyond.Notifications))
		}
		for i, notice := range beyond.Notifications {
			if notice.Number != first+int64(i) {
				t.Fatalf("notify.list after %d notification %d number = %d, want %d",
					afterMax, i, notice.Number, first+int64(i))
			}
		}
		if beyond.Last == nil || *beyond.Last != first+2 || beyond.More == nil || *beyond.More {
			t.Fatalf("notify.list after %d last=%v more=%v, want %d and false",
				afterMax, beyond.Last, beyond.More, first+2)
		}

		afterLast := first + 2
		_, body, empty := notifyRaw(t, engineer, &afterLast)
		requireEmptyNoticeBody(t, body)
		if len(empty.Notifications) != 0 {
			t.Fatalf("notify.list after %d = %+v, want empty", afterLast, empty)
		}
	})

	t.Run("REQ-notice-027", func(t *testing.T) {
		const recipient = "engineer-1-027"
		engineer := h.Session(project, recipient)
		ids := createUnits(t, architect, unitTitles("exit 027", 2))
		dispatchUnits(t, architect, ids, recipient)
		engineer.Exit()

		landUnits(t, architect, ids, commit)
		h.Settle()

		recovered := h.Session(project, recipient)
		page := listNotifications(t, recovered, nil)
		if len(page.Notifications) != 2 {
			t.Fatalf("recovered session got %d notifications, want 2", len(page.Notifications))
		}
		first := page.Notifications[0].Number
		for i, notice := range page.Notifications {
			if notice.Number != first+int64(i) || notice.Event != "unit-landed" {
				t.Fatalf("recovered notification %d = %+v, want number %d unit-landed", i, notice, first+int64(i))
			}
			if notice.Item == nil || notice.Item.ID != ids[i] {
				t.Fatalf("recovered notification %d item = %+v, want item %d", i, notice.Item, ids[i])
			}
			if len(notice.Recipients) != 1 || notice.Recipients[0] != recipient {
				t.Fatalf("recovered notification %d recipients = %v, want [%s]", i, notice.Recipients, recipient)
			}
		}
		if page.Last == nil || *page.Last != first+1 || page.More == nil || *page.More {
			t.Fatalf("recovered notify.list last=%v more=%v, want %d and false", page.Last, page.More, first+1)
		}
	})

	// pagination-count checks REQ-notice-025 and REQ-notice-026 with more than
	// 100 notifications and an after value beyond the largest number.
	t.Run("pagination-count", func(t *testing.T) {
		const recipient = "engineer-1-count"
		const units = 51
		const total = units * 2
		engineer := h.Session(project, recipient)
		ids := createOwnedAndLand(t, engineer, architect, recipient, unitTitles("count", units), commit)
		h.Settle()

		pages := collectPages(t, engineer, total)
		if pages.firstLen != 100 || !pages.firstMore {
			t.Fatalf("first page has %d notifications and more=%v, want 100 and true", pages.firstLen, pages.firstMore)
		}
		if len(pages.pages) < 2 {
			t.Fatalf("pagination returned %d pages, want at least 2", len(pages.pages))
		}
		requireTextBytesWithinLimit(t, pages.pages)
		for i, notice := range pages.notifications {
			wantEvent := "unit-landed"
			if i%2 == 1 {
				wantEvent = "unit-ended"
			}
			if notice.Event != wantEvent || notice.Text == "" {
				t.Fatalf("notification %d = %+v, want non-empty %s", i, notice, wantEvent)
			}
			wantItem := ids[i/2]
			if notice.Item == nil || notice.Item.ID != wantItem {
				t.Fatalf("notification %d item = %+v, want item %d", i, notice.Item, wantItem)
			}
			if len(notice.Recipients) != 1 || notice.Recipients[0] != recipient {
				t.Fatalf("notification %d recipients = %v, want [%s]", i, notice.Recipients, recipient)
			}
		}
	})

	// pagination-size checks REQ-notice-025 and REQ-notice-026 with the 32 KiB
	// text limit from the plan's notification query case.
	t.Run("pagination-size", func(t *testing.T) {
		const recipient = "engineer-1-size"
		const units = 5
		const total = units * 2
		engineer := h.Session(project, recipient)
		titles := make([]string, units)
		for i := range titles {
			titles[i] = fmt.Sprintf("size-%03d-%s", i, strings.Repeat("x", 3500))
		}
		ids := createOwnedAndLand(t, engineer, architect, recipient, titles, commit)
		h.Settle()

		pages := collectPages(t, engineer, total)
		if pages.firstLen >= total || pages.firstLen >= 100 || !pages.firstMore {
			t.Fatalf("first page has %d notifications and more=%v, want a size split below %d with more=true",
				pages.firstLen, pages.firstMore, total)
		}
		requireTextBytesWithinLimit(t, pages.pages)
		totalBytes := 0
		for i, notice := range pages.notifications {
			totalBytes += len(notice.Text)
			wantItem := ids[i/2]
			if notice.Item == nil || notice.Item.ID != wantItem {
				t.Fatalf("notification %d item = %+v, want item %d", i, notice.Item, wantItem)
			}
		}
		if totalBytes <= 32*1024 {
			t.Fatalf("all notification text = %d bytes, want more than 32 KiB to exercise the size limit", totalBytes)
		}
	})

	// within-one-second checks the plan's 1-second notification query case twenty times without
	// advancing the manual clock.
	t.Run("within-one-second", func(t *testing.T) {
		const recipient = "engineer-1-timing"
		const iterations = 20
		engineer := h.Session(project, recipient)
		ids := createUnits(t, architect, unitTitles("timing", iterations))
		dispatchUnits(t, architect, ids, recipient)
		h.Settle()
		startClock := h.Clock().Now()

		var last int64
		for i, id := range ids {
			start := time.Now()
			recordEvents(t, architect, "landed", []int64{id}, map[string]any{"commit": commit})
			h.Settle()
			var after *int64
			if last != 0 {
				value := last
				after = &value
			}
			page := listNotifications(t, engineer, after)
			elapsed := time.Since(start)
			var want int64
			if last != 0 {
				want = last + 1
			}
			notice := requireOneNotification(t, page, want, "unit-landed", id, recipient)
			last = notice.Number
			if elapsed >= time.Second {
				t.Fatalf("iteration %d: notification %d available after %s, want less than 1s", i, last, elapsed)
			}
		}
		if !h.Clock().Now().Equal(startClock) {
			t.Fatalf("manual clock moved from %v to %v", startClock, h.Clock().Now())
		}
	})

	// restart checks the plan's notification query restart case with REQ-notice-025,
	// REQ-notice-026 and REQ-notice-028: the original session and number see the
	// old notifications unchanged and the new one without loss or duplicates.
	t.Run("restart", func(t *testing.T) {
		const recipient = "engineer-1-restart"
		engineer := h.Session(project, recipient)
		beforeIDs := createAndLand(t, architect, recipient, []string{"restart before a", "restart before b"}, commit)
		h.Settle()

		before := listNotifications(t, engineer, nil)
		if len(before.Notifications) != 2 || before.Last == nil || before.More == nil || *before.More {
			t.Fatalf("notifications before restart = %+v, want two and no more", before)
		}
		first := before.Notifications[0].Number
		if first <= 0 || before.Notifications[1].Number != first+1 || *before.Last != first+1 {
			t.Fatalf("notifications before restart = %+v, want consecutive numbers starting at a positive number", before)
		}
		for i, notice := range before.Notifications {
			if notice.Event != "unit-landed" || notice.Item == nil || notice.Item.ID != beforeIDs[i] {
				t.Fatalf("notification %d before restart = %+v, want unit-landed for item %d", i, notice, beforeIDs[i])
			}
		}
		oldLast := *before.Last

		h.Restart()
		h.Settle()
		newIDs := createAndLand(t, architect, recipient, []string{"restart after"}, commit)
		h.Settle()

		all := listNotifications(t, engineer, nil)
		if len(all.Notifications) != 3 {
			t.Fatalf("notifications after restart = %d, want all 3: %+v", len(all.Notifications), all.Notifications)
		}
		for i, notice := range all.Notifications {
			if notice.Number != first+int64(i) {
				t.Fatalf("notification %d after restart has number %d, want %d", i, notice.Number, first+int64(i))
			}
		}
		requireSameNotification(t, all.Notifications[0], before.Notifications[0])
		requireSameNotification(t, all.Notifications[1], before.Notifications[1])
		added := all.Notifications[2]
		if added.Number != oldLast+1 || added.Event != "unit-landed" || added.Text == "" {
			t.Fatalf("new notification after restart = %+v, want number %d unit-landed with text", added, oldLast+1)
		}
		if added.Item == nil || added.Item.ID != newIDs[0] {
			t.Fatalf("new notification after restart item = %+v, want item %d", added.Item, newIDs[0])
		}
		if len(added.Recipients) != 1 || added.Recipients[0] != recipient {
			t.Fatalf("new notification recipients = %v, want [%s]", added.Recipients, recipient)
		}
		if all.Last == nil || *all.Last != added.Number || all.More == nil || *all.More {
			t.Fatalf("notify.list after restart last=%v more=%v, want %d and false", all.Last, all.More, added.Number)
		}

		afterOld := listNotifications(t, engineer, &oldLast)
		if len(afterOld.Notifications) != 1 {
			t.Fatalf("notify.list after %d after restart returned %d notifications, want the new one: %+v",
				oldLast, len(afterOld.Notifications), afterOld.Notifications)
		}
		requireSameNotification(t, afterOld.Notifications[0], added)
		if afterOld.Last == nil || *afterOld.Last != added.Number || afterOld.More == nil || *afterOld.More {
			t.Fatalf("notify.list after %d after restart last=%v more=%v, want %d and false",
				oldLast, afterOld.Last, afterOld.More, added.Number)
		}
	})
}
