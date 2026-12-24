package notices

import (
	"errors"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	l2StreamName        = "notify.notifications"
	l2StreamRetention   = 5 * time.Millisecond
	l2StreamCleanupWait = 50 * time.Millisecond
)

func l2StreamServiceDB(t *testing.T, h *testkit.Harness) *gorm.DB {
	t.Helper()
	return testkit.Resolve[speeddb.Database](h).DB()
}

func l2StreamLatest(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	latest, err := h.ChangelogLog().Latest(l2StreamServiceDB(t, h), l2StreamName)
	if err != nil {
		t.Fatalf("reading latest position of %q: %v", l2StreamName, err)
	}
	return latest
}

func l2StreamEntryCount(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	var count int64
	if err := l2StreamServiceDB(t, h).Raw(
		`SELECT count(*) FROM changelog_entries WHERE stream = ?`, l2StreamName,
	).Scan(&count).Error; err != nil {
		t.Fatalf("counting entries of %q: %v", l2StreamName, err)
	}
	return count
}

// TestNoticeStream checks notify.events after the notification log entries
// expire and are swept: the notification rows remain queryable by number with
// the same numbers, and new notifications continue from the stream's latest
// position.
func TestNoticeStream(t *testing.T) {
	h, architect, commit := setupNotificationHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.Notify.Retention = l2StreamRetention
	}))
	const recipient = "engineer-stream-cleanup"
	engineer := h.Session(project, recipient)

	prefixIDs := createAndLand(t, architect, recipient, []string{
		"stream cleanup a",
		"stream cleanup b",
		"stream cleanup c",
	}, commit)
	h.Settle()

	beforeRaw, beforeBody, before := notifyRaw(t, engineer, nil)
	requireNoticeBody(t, beforeBody)
	if len(before.Notifications) != 3 {
		t.Fatalf("notifications before cleanup = %d, want 3; body %s", len(before.Notifications), beforeRaw.Body)
	}
	first := before.Notifications[0].Number
	for i, notice := range before.Notifications {
		if notice.Number != first+int64(i) {
			t.Fatalf("notification %d before cleanup has number %d, want %d", i, notice.Number, first+int64(i))
		}
		if notice.Event != "unit-landed" || notice.Item == nil || notice.Item.ID != prefixIDs[i] {
			t.Fatalf("notification %d before cleanup = %+v, want unit-landed for item %d", i, notice, prefixIDs[i])
		}
		if len(notice.Recipients) != 1 || notice.Recipients[0] != recipient {
			t.Fatalf("notification %d before cleanup recipients = %v, want [%s]", i, notice.Recipients, recipient)
		}
	}
	if before.Last == nil || *before.Last != first+2 || before.More != nil {
		t.Fatalf("notify.events before cleanup last=%v more=%v, want %d and no more", before.Last, before.More, first+2)
	}

	beforeLatest := l2StreamLatest(t, h)
	if beforeLatest != *before.Last {
		t.Fatalf("stream latest before cleanup = %d, want notification last %d", beforeLatest, *before.Last)
	}
	if got := l2StreamEntryCount(t, h); got != 3 {
		t.Fatalf("changelog entries before cleanup = %d, want 3", got)
	}
	page, err := h.ChangelogLog().Read(l2StreamServiceDB(t, h), l2StreamName, 0, 10)
	if err != nil {
		t.Fatalf("reading stream before cleanup: %v", err)
	}
	if len(page.Entries) != 3 {
		t.Fatalf("stream entries before cleanup = %d, want 3", len(page.Entries))
	}
	for i, entry := range page.Entries {
		if entry.Position != first+int64(i) {
			t.Fatalf("stream entry %d before cleanup has position %d, want %d", i, entry.Position, first+int64(i))
		}
	}

	time.Sleep(l2StreamCleanupWait)
	h.Restart()
	h.Settle()

	if got := l2StreamEntryCount(t, h); got != 0 {
		t.Fatalf("changelog entries after cleanup = %d, want 0", got)
	}
	if got := l2StreamLatest(t, h); got != beforeLatest {
		t.Fatalf("stream latest after cleanup = %d, want unchanged %d", got, beforeLatest)
	}
	page, err = h.ChangelogLog().Read(l2StreamServiceDB(t, h), l2StreamName, 0, 10)
	if !errors.Is(err, changelog.ErrBeforeFloor) {
		t.Fatalf("Read after 0 after cleanup = page %+v, err %v, want ErrBeforeFloor", page, err)
	}
	if page.Floor != beforeLatest+1 {
		t.Fatalf("stream floor after cleanup = %d, want %d", page.Floor, beforeLatest+1)
	}
	page, err = h.ChangelogLog().Read(l2StreamServiceDB(t, h), l2StreamName, beforeLatest, 10)
	if err != nil {
		t.Fatalf("Read after latest %d after cleanup: %v", beforeLatest, err)
	}
	if len(page.Entries) != 0 || page.Next != beforeLatest || page.Floor != beforeLatest+1 {
		t.Fatalf("Read after latest %d after cleanup = %+v, want empty page at floor %d", beforeLatest, page, beforeLatest+1)
	}

	afterRaw, afterBody, after := notifyRaw(t, engineer, nil)
	requireNoticeBody(t, afterBody)
	if len(after.Notifications) != len(before.Notifications) {
		t.Fatalf("notifications after cleanup = %d, want %d; body %s",
			len(after.Notifications), len(before.Notifications), afterRaw.Body)
	}
	if after.Last == nil || *after.Last != *before.Last || after.More != nil {
		t.Fatalf("notify.events after cleanup last=%v more=%v, want %d and no more", after.Last, after.More, *before.Last)
	}
	for i := range before.Notifications {
		requireSameNotification(t, after.Notifications[i], before.Notifications[i])
	}

	afterFirst := first
	tailRaw, tailBody, tail := notifyRaw(t, engineer, &afterFirst)
	requireNoticeBody(t, tailBody)
	if len(tail.Notifications) != 2 {
		t.Fatalf("notify.events after %d after cleanup returned %d notifications, want 2; body %s",
			afterFirst, len(tail.Notifications), tailRaw.Body)
	}
	requireSameNotification(t, tail.Notifications[0], before.Notifications[1])
	requireSameNotification(t, tail.Notifications[1], before.Notifications[2])

	newIDs := createAndLand(t, architect, recipient, []string{"stream cleanup d"}, commit)
	h.Settle()

	// The tail query adopted after=first, so an omitted after now resumes from
	// that acknowledged position; explicit 0 still returns all retained rows.
	zero := int64(0)
	allRaw, allBody, all := notifyRaw(t, engineer, &zero)
	requireNoticeBody(t, allBody)
	if len(all.Notifications) != 4 {
		t.Fatalf("notifications after new publish = %d, want 4; body %s", len(all.Notifications), allRaw.Body)
	}
	for i := range before.Notifications {
		requireSameNotification(t, all.Notifications[i], before.Notifications[i])
	}
	added := all.Notifications[3]
	if added.Number != beforeLatest+1 {
		t.Fatalf("new notification after cleanup = %d, want %d", added.Number, beforeLatest+1)
	}
	if added.Event != "unit-landed" || added.Item == nil || added.Item.ID != newIDs[0] {
		t.Fatalf("new notification after cleanup = %+v, want unit-landed for item %d", added, newIDs[0])
	}
	if len(added.Recipients) != 1 || added.Recipients[0] != recipient {
		t.Fatalf("new notification recipients = %v, want [%s]", added.Recipients, recipient)
	}
	if all.Last == nil || *all.Last != added.Number || all.More != nil {
		t.Fatalf("notify.events after new publish last=%v more=%v, want %d and no more", all.Last, all.More, added.Number)
	}

	afterBeforeLatest := beforeLatest
	addedRaw, addedBody, addedPage := notifyRaw(t, engineer, &afterBeforeLatest)
	requireNoticeBody(t, addedBody)
	if len(addedPage.Notifications) != 1 {
		t.Fatalf("notify.events after %d after new publish returned %d notifications, want 1; body %s",
			afterBeforeLatest, len(addedPage.Notifications), addedRaw.Body)
	}
	requireSameNotification(t, addedPage.Notifications[0], added)

	if got := l2StreamLatest(t, h); got != added.Number {
		t.Fatalf("stream latest after new publish = %d, want %d", got, added.Number)
	}
	page, err = h.ChangelogLog().Read(l2StreamServiceDB(t, h), l2StreamName, beforeLatest, 10)
	if err != nil {
		t.Fatalf("reading stream after new publish: %v", err)
	}
	if len(page.Entries) != 1 || page.Entries[0].Position != added.Number {
		t.Fatalf("stream entries after new publish = %+v, want one at position %d", page.Entries, added.Number)
	}
}
