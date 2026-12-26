package notices

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

// TestNoticeEvents checks the notify.events requirements.
func TestNoticeEvents(t *testing.T) {
	h, architect, commit := setupNotificationHarness(t)

	t.Run("REQ-notice-001-030", func(t *testing.T) {
		const recipient = "engineer-1-001"
		engineer := h.Session(project, recipient)
		startClock := h.Clock().Now()

		_, body, page := notifyRaw(t, engineer, nil)
		requireEmptyNoticeBody(t, body)
		if len(page.Notifications) != 0 || page.Last != nil || page.More != nil {
			t.Fatalf("initial notify.events = %+v, want only empty notifications", page)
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
			t.Fatalf("notify.events after %d = %+v, want only empty notifications", after, page)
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
			t.Fatalf("notify.events without after returned %d notifications, want 3", len(all.Notifications))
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
		if all.Last == nil || *all.Last != first+2 || all.More != nil {
			t.Fatalf("notify.events all last=%v more=%v, want %d and no more", all.Last, all.More, first+2)
		}

		afterFirst := first
		rest := listNotifications(t, engineer, &afterFirst)
		if len(rest.Notifications) != 2 ||
			rest.Notifications[0].Number != first+1 ||
			rest.Notifications[1].Number != first+2 {
			t.Fatalf("notify.events after %d = %+v, want numbers %d and %d",
				first, rest.Notifications, first+1, first+2)
		}
		if rest.Last == nil || *rest.Last != first+2 || rest.More != nil {
			t.Fatalf("notify.events after %d last=%v more=%v, want %d and no more",
				first, rest.Last, rest.More, first+2)
		}

		afterMax := first + 99
		beyond := listNotifications(t, engineer, &afterMax)
		if len(beyond.Notifications) != 2 {
			t.Fatalf("notify.events after %d returned %d notifications, want 2 from acked %d",
				afterMax, len(beyond.Notifications), first)
		}
		for i, notice := range beyond.Notifications {
			want := first + 1 + int64(i)
			if notice.Number != want {
				t.Fatalf("notify.events after %d notification %d number = %d, want %d",
					afterMax, i, notice.Number, want)
			}
		}
		if beyond.Reset == nil || !*beyond.Reset {
			t.Fatalf("notify.events after %d reset = %v, want true", afterMax, beyond.Reset)
		}
		if beyond.Last == nil || *beyond.Last != first+2 || beyond.More != nil {
			t.Fatalf("notify.events after %d last=%v more=%v, want %d and no more",
				afterMax, beyond.Last, beyond.More, first+2)
		}
		requireNoticeReadPositions(t, h, recipient, first, first+2)

		afterLast := first + 2
		_, body, empty := notifyRaw(t, engineer, &afterLast)
		requireEmptyNoticeBody(t, body)
		if len(empty.Notifications) != 0 {
			t.Fatalf("notify.events after %d = %+v, want empty", afterLast, empty)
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
		if page.Last == nil || *page.Last != first+1 || page.More != nil {
			t.Fatalf("recovered notify.events last=%v more=%v, want %d and no more", page.Last, page.More, first+1)
		}
	})

	// pagination-count checks REQ-notice-025 and REQ-notice-026 with more than 100 notifications.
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

	// pagination-size checks REQ-notice-025 and REQ-notice-026 with the 32 KiB text limit.
	t.Run("pagination-size", func(t *testing.T) {
		const recipient = "engineer-1-size"
		const units = 5
		const total = units * 2
		engineer := h.Session(project, recipient)
		ids := createUnits(t, engineer, unitTitles("size", units))
		if err := dbtx.Write(context.Background(), l2StreamServiceDB(t, h), func(tx *gorm.DB) error {
			for i, id := range ids {
				longTitle := fmt.Sprintf("size-%03d-%s", i, strings.Repeat("x", 3500))
				if err := tx.Exec(`UPDATE items SET title = ? WHERE id = ?`, longTitle, id).Error; err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("write long titles directly: %v", err)
		}
		dispatchUnits(t, architect, ids, recipient)
		landUnits(t, architect, ids, commit)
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

	// within-one-second checks that each new notification becomes visible within the real-time limit without advancing the manual clock.
	t.Run("within-one-second", func(t *testing.T) {
		const recipient = "engineer-1-timing"
		const iterations = 20
		engineer := h.Session(project, recipient)
		ids := createUnits(t, architect, unitTitles("timing", iterations))
		dispatchUnits(t, architect, ids, recipient)
		h.Settle()
		startClock := h.Clock().Now()
		limit := time.Second
		if raceDetectorEnabled {
			limit = 5 * time.Second
		}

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
			t.Logf("iteration %d: notification %d available after %s", i, last, elapsed)
			if elapsed >= limit {
				t.Fatalf("iteration %d: notification %d available after %s, want less than %s", i, last, elapsed, limit)
			}
		}
		if !h.Clock().Now().Equal(startClock) {
			t.Fatalf("manual clock moved from %v to %v", startClock, h.Clock().Now())
		}
	})

	// restart checks REQ-notice-025, REQ-notice-026 and REQ-notice-028 across a service restart.
	t.Run("restart", func(t *testing.T) {
		const recipient = "engineer-1-restart"
		engineer := h.Session(project, recipient)
		beforeIDs := createAndLand(t, architect, recipient, []string{"restart before a", "restart before b"}, commit)
		h.Settle()

		before := listNotifications(t, engineer, nil)
		if len(before.Notifications) != 2 || before.Last == nil || before.More != nil {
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
		if all.Last == nil || *all.Last != added.Number || all.More != nil {
			t.Fatalf("notify.events after restart last=%v more=%v, want %d and no more", all.Last, all.More, added.Number)
		}

		afterOld := listNotifications(t, engineer, &oldLast)
		if len(afterOld.Notifications) != 1 {
			t.Fatalf("notify.events after %d after restart returned %d notifications, want the new one: %+v",
				oldLast, len(afterOld.Notifications), afterOld.Notifications)
		}
		requireSameNotification(t, afterOld.Notifications[0], added)
		if afterOld.Last == nil || *afterOld.Last != added.Number || afterOld.More != nil {
			t.Fatalf("notify.events after %d after restart last=%v more=%v, want %d and no more",
				oldLast, afterOld.Last, afterOld.More, added.Number)
		}
	})

	t.Run("omitted after resumes from acked and explicit zero reads all", func(t *testing.T) {
		const recipient = "engineer-1-read-omitted"
		engineer := h.Session(project, recipient)
		createAndLand(t, architect, recipient, []string{"read omitted a", "read omitted b", "read omitted c"}, commit)
		h.Settle()

		all := listNotifications(t, engineer, nil)
		if len(all.Notifications) != 3 || all.Reset != nil {
			t.Fatalf("omitted query = %d notifications reset %v, want 3 and no reset", len(all.Notifications), all.Reset)
		}
		first := all.Notifications[0].Number
		last := all.Notifications[2].Number
		requireNoticeReadPositions(t, h, recipient, 0, last)

		afterFirst := first
		tail := listNotifications(t, engineer, &afterFirst)
		if len(tail.Notifications) != 2 || tail.Reset != nil {
			t.Fatalf("adopted after %d = %d notifications reset %v, want 2 and no reset",
				first, len(tail.Notifications), tail.Reset)
		}
		requireNoticeReadPositions(t, h, recipient, first, last)

		resumed := listNotifications(t, engineer, nil)
		if len(resumed.Notifications) != 2 ||
			resumed.Notifications[0].Number != first+1 ||
			resumed.Notifications[1].Number != last ||
			resumed.Reset != nil {
			t.Fatalf("omitted after from acked %d = %+v reset %v, want numbers %d and %d",
				first, resumed.Notifications, resumed.Reset, first+1, last)
		}
		requireNoticeReadPositions(t, h, recipient, first, last)

		zero := int64(0)
		zeroPage := listNotifications(t, engineer, &zero)
		if len(zeroPage.Notifications) != 3 || zeroPage.Reset != nil {
			t.Fatalf("explicit after=0 = %d notifications reset %v, want all 3 adopted",
				len(zeroPage.Notifications), zeroPage.Reset)
		}
		requireNoticeReadPositions(t, h, recipient, first, last)
	})

	t.Run("adopted after boundaries", func(t *testing.T) {
		const recipient = "engineer-1-read-adopted"
		engineer := h.Session(project, recipient)
		createAndLand(t, architect, recipient, []string{"read adopted a", "read adopted b"}, commit)
		h.Settle()

		all := listNotifications(t, engineer, nil)
		if len(all.Notifications) != 2 || all.Reset != nil {
			t.Fatalf("omitted query = %d notifications reset %v, want 2 and no reset", len(all.Notifications), all.Reset)
		}
		first := all.Notifications[0].Number
		last := all.Notifications[1].Number
		requireNoticeReadPositions(t, h, recipient, 0, last)

		afterFirst := first
		tail := listNotifications(t, engineer, &afterFirst)
		if len(tail.Notifications) != 1 || tail.Notifications[0].Number != last || tail.Reset != nil {
			t.Fatalf("adopted after %d = %+v reset %v, want [%d] without reset",
				first, tail.Notifications, tail.Reset, last)
		}
		requireNoticeReadPositions(t, h, recipient, first, last)

		atOffered := last
		empty := listNotifications(t, engineer, &atOffered)
		if len(empty.Notifications) != 0 || empty.Reset != nil || empty.Last != nil || empty.More != nil {
			t.Fatalf("after=offered %d = %+v, want adopted empty without last or more", last, empty)
		}
		requireNoticeReadPositions(t, h, recipient, last, last)
	})

	t.Run("non-adopted after with candidates returns only below after from acked", func(t *testing.T) {
		const recipient = "engineer-1-read-reset-candidate"
		engineer := h.Session(project, recipient)
		createAndLand(t, architect, recipient, []string{"read reset a", "read reset b", "read reset c"}, commit)
		h.Settle()

		all := listNotifications(t, engineer, nil)
		if len(all.Notifications) != 3 {
			t.Fatalf("initial query returned %d notifications, want 3", len(all.Notifications))
		}
		first := all.Notifications[0].Number
		last := all.Notifications[2].Number
		afterFirst := first
		_ = listNotifications(t, engineer, &afterFirst)
		requireNoticeReadPositions(t, h, recipient, first, last)

		beyond := last + 50
		page := listNotifications(t, engineer, &beyond)
		if len(page.Notifications) != 2 ||
			page.Notifications[0].Number != first+1 ||
			page.Notifications[1].Number != last {
			t.Fatalf("non-adopted after %d returned %+v, want numbers %d and %d from acked %d",
				beyond, page.Notifications, first+1, last, first)
		}
		if page.Reset == nil || !*page.Reset {
			t.Fatalf("non-adopted after %d reset = %v, want true", beyond, page.Reset)
		}
		if page.Last == nil || *page.Last != last || page.More != nil {
			t.Fatalf("non-adopted after %d last=%v more=%v, want %d and no more",
				beyond, page.Last, page.More, last)
		}
		requireNoticeReadPositions(t, h, recipient, first, last)
	})

	t.Run("non-adopted after without candidates crosses after and is then adopted", func(t *testing.T) {
		const recipient = "engineer-1-read-reset-cross"
		engineer := h.Session(project, recipient)
		createAndLand(t, architect, recipient, []string{"read cross a"}, commit)
		h.Settle()

		firstPage := listNotifications(t, engineer, nil)
		if len(firstPage.Notifications) != 1 {
			t.Fatalf("initial query returned %d notifications, want 1", len(firstPage.Notifications))
		}
		first := firstPage.Notifications[0].Number
		afterFirst := first
		_ = listNotifications(t, engineer, &afterFirst)
		requireNoticeReadPositions(t, h, recipient, first, first)

		createAndLand(t, architect, recipient, []string{"read cross b"}, commit)
		h.Settle()
		second := latestNoticeNumberForSession(t, h, recipient)
		if second <= first {
			t.Fatalf("second notification number = %d, want greater than %d", second, first)
		}
		page := listNotifications(t, engineer, &second)
		if len(page.Notifications) != 1 || page.Notifications[0].Number != second {
			t.Fatalf("non-adopted after %d without candidates returned %+v, want [%d]",
				second, page.Notifications, second)
		}
		if page.Reset == nil || !*page.Reset {
			t.Fatalf("non-adopted after %d without candidates reset = %v, want true", second, page.Reset)
		}
		if page.Last == nil || *page.Last != second || page.More != nil {
			t.Fatalf("non-adopted after %d without candidates last=%v more=%v, want %d and no more",
				second, page.Last, page.More, second)
		}
		requireNoticeReadPositions(t, h, recipient, first, second)

		retry := listNotifications(t, engineer, &second)
		if len(retry.Notifications) != 0 || retry.Reset != nil || retry.Last != nil || retry.More != nil {
			t.Fatalf("retried after %d = %+v, want adopted empty response", second, retry)
		}
		requireNoticeReadPositions(t, h, recipient, second, second)
	})

	t.Run("empty reset", func(t *testing.T) {
		const recipient = "engineer-1-read-empty-reset"
		engineer := h.Session(project, recipient)
		after := int64(50)
		_, body, page := notifyRaw(t, engineer, &after)
		requireEmptyNoticeBody(t, body)
		if len(page.Notifications) != 0 || page.Last != nil || page.More != nil ||
			page.Reset == nil || !*page.Reset {
			t.Fatalf("empty reset = %+v reset %v, want empty with reset true", page, page.Reset)
		}
		if got := strings.TrimSpace(string(body["reset"])); got != "true" {
			t.Fatalf("empty reset body reset = %q, want true", got)
		}
		requireNoticeReadPositions(t, h, recipient, 0, 0)
	})

	t.Run("reset pagination reports more and second page is adopted", func(t *testing.T) {
		const recipient = "engineer-1-read-reset-pages"
		const units = 51
		engineer := h.Session(project, recipient)
		createOwnedAndLand(t, engineer, architect, recipient, unitTitles("read reset pages", units), commit)
		h.Settle()

		after := int64(1_000_000)
		_, body, first := notifyRaw(t, engineer, &after)
		requireNoticeBody(t, body)
		if len(first.Notifications) != 100 {
			t.Fatalf("first reset page has %d notifications, want 100", len(first.Notifications))
		}
		firstNumber := first.Notifications[0].Number
		lastFirst := first.Notifications[99].Number
		if firstNumber <= 0 || lastFirst != firstNumber+99 {
			t.Fatalf("first reset page numbers = %d..%d, want 100 consecutive numbers",
				firstNumber, lastFirst)
		}
		if first.Reset == nil || !*first.Reset {
			t.Fatalf("first reset page reset = %v, want true", first.Reset)
		}
		if first.Last == nil || *first.Last != lastFirst || first.More == nil || !*first.More {
			t.Fatalf("first reset page last=%v more=%v, want %d and true",
				first.Last, first.More, lastFirst)
		}
		requireNoticeReadPositions(t, h, recipient, 0, lastFirst)

		next := *first.Last
		_, body, second := notifyRaw(t, engineer, &next)
		requireNoticeBody(t, body)
		if len(second.Notifications) != 2 ||
			second.Notifications[0].Number != lastFirst+1 ||
			second.Notifications[1].Number != lastFirst+2 {
			t.Fatalf("second reset page = %+v, want numbers %d and %d",
				second.Notifications, lastFirst+1, lastFirst+2)
		}
		if second.Reset != nil || second.Last == nil || *second.Last != lastFirst+2 || second.More != nil {
			t.Fatalf("second reset page reset=%v last=%v more=%v, want adopted/%d/absent",
				second.Reset, second.Last, second.More, lastFirst+2)
		}
		requireNoticeReadPositions(t, h, recipient, lastFirst, lastFirst+2)
	})

	t.Run("retention deletion does not cause reset", func(t *testing.T) {
		const recipient = "engineer-1-read-retention"
		engineer := h.Session(project, recipient)
		createAndLand(t, architect, recipient, []string{"retention a", "retention b", "retention c"}, commit)
		h.Settle()

		all := listNotifications(t, engineer, nil)
		if len(all.Notifications) != 3 {
			t.Fatalf("initial query returned %d notifications, want 3", len(all.Notifications))
		}
		first := all.Notifications[0].Number
		last := all.Notifications[2].Number
		requireNoticeReadPositions(t, h, recipient, 0, last)

		if err := h.DB().Exec(`DELETE FROM notifications WHERE number = ?`, first).Error; err != nil {
			t.Fatalf("delete old notification %d: %v", first, err)
		}
		after := first
		page := listNotifications(t, engineer, &after)
		if len(page.Notifications) != 2 ||
			page.Notifications[0].Number != first+1 ||
			page.Notifications[1].Number != last {
			t.Fatalf("after deleted number %d returned %+v, want numbers %d and %d",
				first, page.Notifications, first+1, last)
		}
		if page.Reset != nil {
			t.Fatalf("after deleted number %d reset = %v, want omitted", first, page.Reset)
		}
		if page.Last == nil || *page.Last != last || page.More != nil {
			t.Fatalf("after deleted number %d last=%v more=%v, want %d and no more",
				first, page.Last, page.More, last)
		}
		requireNoticeReadPositions(t, h, recipient, first, last)
	})
}

// TestNoticeDeliveryFields checks the optional notification fields on the wire:
// normal notifications omit delivery-only fields, shelving retries strictly
// decode delayed as true, issue-comments-before decodes exactly, and anomaly
// notifications project closed_anomalies from the bound reconcile state.
func TestNoticeDeliveryFields(t *testing.T) {
	h, architect, commit := setupNotificationHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 5 * time.Minute
	}))

	t.Run("normal notification omits optional delivery fields", func(t *testing.T) {
		const recipient = "engineer-delivery-normal"
		engineer := h.Session(project, recipient)
		ids := createAndLand(t, architect, recipient, []string{"delivery normal unit"}, commit)
		h.Settle()

		r, body, page := notifyRaw(t, engineer, nil)
		requireNoticeBody(t, body)
		notice := requireOneNotification(t, page, 0, "unit-landed", ids[0], recipient)
		if notice.Delayed || notice.ClosedAnomalies != nil || notice.Train != nil {
			t.Fatalf("normal notification fields = delayed=%v closed_anomalies=%v train=%+v, want omitted",
				notice.Delayed, notice.ClosedAnomalies, notice.Train)
		}
		raw := rawNotificationObjects(t, body)
		if len(raw) != 1 {
			t.Fatalf("notifications raw objects = %d, want 1: %s", len(raw), r.Body)
		}
		for _, key := range []string{"delayed", "closed_anomalies", "train"} {
			if value, ok := raw[0][key]; ok {
				t.Fatalf("normal notification has optional field %q = %s; body %s", key, value, r.Body)
			}
		}
	})

	t.Run("delayed retry decodes delayed true", func(t *testing.T) {
		const recipient = "engineer-delivery-delayed"
		engineer := h.Session(project, recipient)
		const trigger = "l2_delivery_block_unit_landed"
		if err := h.DB().Exec(`CREATE TRIGGER ` + trigger + ` BEFORE INSERT ON notifications
			WHEN NEW.event = 'unit-landed'
			BEGIN SELECT RAISE(ABORT, 'blocked unit-landed notification'); END`).Error; err != nil {
			t.Fatalf("creating notification blocker trigger: %v", err)
		}
		dropped := false
		defer func() {
			if !dropped {
				_ = h.DB().Exec(`DROP TRIGGER IF EXISTS ` + trigger).Error
			}
		}()

		ids := createAndLand(t, architect, recipient, []string{"delivery delayed unit"}, commit)
		h.Elapse(10 * time.Minute)
		if got := listNotifications(t, engineer, nil); len(got.Notifications) != 0 {
			t.Fatalf("engineer received %d notifications before shelving: %+v", len(got.Notifications), got.Notifications)
		}
		h.Elapse(5 * time.Minute)
		if err := h.DB().Exec(`DROP TRIGGER ` + trigger).Error; err != nil {
			t.Fatalf("dropping notification blocker trigger: %v", err)
		}
		dropped = true
		h.Elapse(time.Hour)

		r, body, page := notifyRaw(t, engineer, nil)
		requireNoticeBody(t, body)
		notice := requireOneNotification(t, page, 0, "unit-landed", ids[0], recipient)
		if !notice.Delayed {
			t.Fatalf("delayed retry notification delayed = false; body %s", r.Body)
		}
		raw := rawNotificationObjects(t, body)
		if len(raw) != 1 {
			t.Fatalf("notifications raw objects = %d, want 1: %s", len(raw), r.Body)
		}
		rawDelayed, ok := raw[0]["delayed"]
		if !ok {
			t.Fatalf("delayed retry notification omits delayed; body %s", r.Body)
		}
		var delayed bool
		if err := json.Unmarshal(rawDelayed, &delayed); err != nil || !delayed {
			t.Fatalf("delayed field = %s, want true; body %s", rawDelayed, r.Body)
		}
		for _, key := range []string{"closed_anomalies", "train"} {
			if value, ok := raw[0][key]; ok {
				t.Fatalf("delayed retry notification has optional field %q = %s; body %s", key, value, r.Body)
			}
		}
	})

	t.Run("issue-comments-before strict fields", func(t *testing.T) {
		const issue = 77
		const title = "Earlier comments unit"
		const ownerName = "architect-delivery-summary"
		owner := h.Session(project, ownerName)
		base := h.Clock().Now().UTC()
		latest := base.Add(2 * time.Minute)
		presetIssueWithComments(t, h, issue, title, base,
			issueComment("alice", "first earlier comment", base.Add(time.Minute)),
			issueComment("bob", "second earlier comment", latest),
		)
		h.Elapse(5 * time.Minute)
		out := createItems(t, owner, []map[string]any{{"kind": "unit", "title": title, "issue": issue}})
		itemID := out.Items[0].ID
		h.Settle()

		r, body, page := notifyRaw(t, owner, nil)
		requireNoticeBody(t, body)
		if len(page.Notifications) != 1 {
			t.Fatalf("owner received %d notifications, want one issue-comments-before: %s", len(page.Notifications), r.Body)
		}
		notice := page.Notifications[0]
		if notice.Event != "issue-comments-before" {
			t.Fatalf("notification event = %q, want issue-comments-before; body %s", notice.Event, r.Body)
		}
		wantText := expectedIssueCommentsBeforeText(itemID, issue, title, 2, latest)
		if notice.Text != wantText {
			t.Fatalf("notification text = %q, want %q; body %s", notice.Text, wantText, r.Body)
		}
		if len(notice.Recipients) != 1 || notice.Recipients[0] != ownerName {
			t.Fatalf("notification recipients = %v, want [%s]; body %s", notice.Recipients, ownerName, r.Body)
		}
		if notice.Project == nil || *notice.Project != project {
			t.Fatalf("notification project = %v, want %q; body %s", notice.Project, project, r.Body)
		}
		if notice.Item == nil || notice.Item.ID != itemID {
			t.Fatalf("notification item = %+v, want item %d; body %s", notice.Item, itemID, r.Body)
		}
		if notice.Delayed || notice.ClosedAnomalies != nil || notice.Train != nil {
			t.Fatalf("summary notification fields = delayed=%v closed_anomalies=%v train=%+v, want omitted",
				notice.Delayed, notice.ClosedAnomalies, notice.Train)
		}
		raw := rawNotificationObjects(t, body)
		if len(raw) != 1 {
			t.Fatalf("notifications raw objects = %d, want 1: %s", len(raw), r.Body)
		}
		for _, key := range []string{"delayed", "closed_anomalies", "train"} {
			if value, ok := raw[0][key]; ok {
				t.Fatalf("summary notification has optional field %q = %s; body %s", key, value, r.Body)
			}
		}
	})

	t.Run("anomaly notification projects closed_anomalies", func(t *testing.T) {
		const recipient = "engineer-delivery-anomalies"
		engineer := h.Session(project, recipient)
		var projectID, recipientID int64
		if err := h.DB().Raw(`SELECT id FROM projects WHERE name = ?`, project).Scan(&projectID).Error; err != nil || projectID == 0 {
			t.Fatalf("reading project ID = %d, err %v", projectID, err)
		}
		if err := h.DB().Raw(`SELECT id FROM sessions WHERE name = ?`, recipient).Scan(&recipientID).Error; err != nil || recipientID == 0 {
			t.Fatalf("reading recipient session ID = %d, err %v", recipientID, err)
		}
		now := h.Clock().Now().UTC()
		insertAnomaly := func(key string) int64 {
			var id int64
			if err := h.DB().Raw(
				`INSERT INTO anomalies (project_id, kind, "key", since, "text", tell, basis, raised_at, notified_at)
				 VALUES (?, 'issue-unrecorded', ?, ?, ?, '["owner"]', '{"basis":"","tips":[]}', ?, ?) RETURNING id`,
				projectID, key, now, "issue remains open in notification delivery test", now, now,
			).Scan(&id).Error; err != nil || id == 0 {
				t.Fatalf("inserting anomaly %q = %d, err %v", key, id, err)
			}
			return id
		}
		clearedID := insertAnomaly("delivery-fields/cleared")
		dismissedID := insertAnomaly("delivery-fields/dismissed")
		wantAnomalies := []int64{dismissedID, clearedID}
		data, err := json.Marshal(map[string]any{
			"project":   project,
			"anomalies": wantAnomalies,
		})
		if err != nil {
			t.Fatalf("encoding stored anomaly notification data: %v", err)
		}
		recordData, err := json.Marshal(struct {
			Recipients []int64 `json:"recipients"`
		}{Recipients: []int64{recipientID}})
		if err != nil {
			t.Fatalf("encoding anomaly notification stream data: %v", err)
		}
		var number int64
		err = dbtx.Write(t.Context(), l2StreamServiceDB(t, h), func(tx *gorm.DB) error {
			var appendErr error
			number, appendErr = h.ChangelogLog().Append(tx, l2StreamName, changelog.Record{
				Kind: "anomaly",
				Data: recordData,
			})
			if appendErr != nil {
				return appendErr
			}
			if insertErr := tx.Exec(
				`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at)
				 VALUES (?, ?, 0, 'anomaly', ?, ?, ?, ?)`,
				number, projectID, now, "issue remains open in notification delivery test", string(data), now,
			).Error; insertErr != nil {
				return insertErr
			}
			return tx.Exec(
				`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
				recipientID, number,
			).Error
		})
		if err != nil || number == 0 {
			t.Fatalf("inserting anomaly notification number = %d, err %v", number, err)
		}

		r, body, page := notifyRaw(t, engineer, nil)
		requireNoticeBody(t, body)
		if len(page.Notifications) != 1 {
			t.Fatalf("notifications = %d, want 1: %+v; body %s", len(page.Notifications), page.Notifications, r.Body)
		}
		open := page.Notifications[0]
		if open.Number != number || open.Event != "anomaly" || open.Project == nil || *open.Project != project ||
			open.Item != nil || open.Text != "issue remains open in notification delivery test" ||
			!slices.Equal(open.Recipients, []string{recipient}) || !slices.Equal(open.Anomalies, wantAnomalies) {
			t.Fatalf("open anomaly notification = %+v, want number %d event anomaly project %q item nil recipients [%s] anomalies %v; body %s",
				open, number, project, recipient, wantAnomalies, r.Body)
		}
		if open.ClosedAnomalies != nil || open.Delayed || open.Train != nil {
			t.Fatalf("open anomaly optional fields = closed_anomalies=%v delayed=%v train=%+v, want omitted",
				open.ClosedAnomalies, open.Delayed, open.Train)
		}
		raw := rawNotificationObjects(t, body)
		if len(raw) != 1 {
			t.Fatalf("notifications raw objects = %d, want 1: %s", len(raw), r.Body)
		}
		for _, key := range []string{"closed_anomalies", "delayed", "train"} {
			if value, ok := raw[0][key]; ok {
				t.Fatalf("open anomaly notification has optional field %q = %s; body %s", key, value, r.Body)
			}
		}

		if err := h.DB().Exec(`UPDATE anomalies SET cleared_at = ? WHERE id = ?`, now.Add(time.Second).UTC(), clearedID).Error; err != nil {
			t.Fatalf("clearing anomaly %d: %v", clearedID, err)
		}
		after := number - 1
		r, body, page = notifyRaw(t, engineer, &after)
		requireNoticeBody(t, body)
		if len(page.Notifications) != 1 {
			t.Fatalf("notifications after clearing = %d, want 1: %+v; body %s", len(page.Notifications), page.Notifications, r.Body)
		}
		oneClosed := page.Notifications[0]
		requireSameNotification(t, oneClosed, open)
		if !slices.Equal(oneClosed.ClosedAnomalies, []int64{clearedID}) {
			t.Fatalf("closed_anomalies after clearing = %v, want [%d]; body %s", oneClosed.ClosedAnomalies, clearedID, r.Body)
		}
		raw = rawNotificationObjects(t, body)
		var rawClosed []int64
		if err := json.Unmarshal(raw[0]["closed_anomalies"], &rawClosed); err != nil || !slices.Equal(rawClosed, []int64{clearedID}) {
			t.Fatalf("raw closed_anomalies after clearing = %s, want [%d]; body %s", raw[0]["closed_anomalies"], clearedID, r.Body)
		}

		r = callOK(t, architect, "reconcile.dismiss", map[string]any{
			"ids":    []int64{dismissedID},
			"reason": "known behavior for closed_anomalies projection",
		})
		var dismissed struct {
			Dismissed []int64 `json:"dismissed"`
			Gone      []int64 `json:"gone"`
		}
		decodeStrict(t, r.Body, &dismissed)
		if !slices.Equal(dismissed.Dismissed, []int64{dismissedID}) || len(dismissed.Gone) != 0 {
			t.Fatalf("reconcile.dismiss = %+v, want anomaly %d dismissed", dismissed, dismissedID)
		}
		r, body, page = notifyRaw(t, engineer, &after)
		requireNoticeBody(t, body)
		if len(page.Notifications) != 1 {
			t.Fatalf("notifications after dismissal = %d, want 1: %+v; body %s", len(page.Notifications), page.Notifications, r.Body)
		}
		bothClosed := page.Notifications[0]
		requireSameNotification(t, bothClosed, open)
		if !slices.Equal(bothClosed.ClosedAnomalies, wantAnomalies) {
			t.Fatalf("closed_anomalies after dismissal = %v, want %v; body %s", bothClosed.ClosedAnomalies, wantAnomalies, r.Body)
		}
		raw = rawNotificationObjects(t, body)
		rawClosed = nil
		if err := json.Unmarshal(raw[0]["closed_anomalies"], &rawClosed); err != nil || !slices.Equal(rawClosed, wantAnomalies) {
			t.Fatalf("raw closed_anomalies after dismissal = %s, want %v; body %s", raw[0]["closed_anomalies"], wantAnomalies, r.Body)
		}
	})
}

func noticeSessionID(t *testing.T, h *testkit.Harness, name string) int64 {
	t.Helper()
	var id int64
	if err := h.DB().Raw(`SELECT id FROM sessions WHERE name = ?`, name).Scan(&id).Error; err != nil || id == 0 {
		t.Fatalf("reading session ID for %q = %d (err %v), want registered session", name, id, err)
	}
	return id
}

func requireNoticeReadPositions(t *testing.T, h *testkit.Harness, name string, wantAcked, wantOffered int64) {
	t.Helper()
	var rows []struct {
		Acked   int64 `gorm:"column:acked"`
		Offered int64 `gorm:"column:offered"`
	}
	if err := h.DB().Raw(
		`SELECT acked, offered FROM notify_reads WHERE session_id = ?`,
		noticeSessionID(t, h, name),
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading notify_reads for %q: %v", name, err)
	}
	if len(rows) != 1 {
		t.Fatalf("notify_reads rows for %q = %d, want 1", name, len(rows))
	}
	if rows[0].Acked != wantAcked || rows[0].Offered != wantOffered {
		t.Fatalf("notify_reads for %q = acked %d offered %d, want acked %d offered %d",
			name, rows[0].Acked, rows[0].Offered, wantAcked, wantOffered)
	}
}

func latestNoticeNumberForSession(t *testing.T, h *testkit.Harness, name string) int64 {
	t.Helper()
	var number int64
	if err := h.DB().Raw(
		`SELECT COALESCE(MAX(n.number), 0)
		FROM notifications n
		JOIN notification_recipients r ON r.number = n.number
		JOIN sessions s ON s.id = r.session_id
		WHERE s.name = ?`,
		name,
	).Scan(&number).Error; err != nil {
		t.Fatalf("reading latest notification number for %q: %v", name, err)
	}
	return number
}
