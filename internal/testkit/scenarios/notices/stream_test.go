package notices

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/core/coretest"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

const (
	streamNotificationsName       = "notify.notifications"
	streamChangelogPollInterval   = time.Second
	streamShortRetention          = 5 * time.Millisecond
	streamCleanupWait             = 50 * time.Millisecond
	streamWakeMessageFormat       = "New notifications up to %d. Call notify.events with woken=%d."
	streamReconcileWithinRuleFile = "status-labels: []\nwithin:\n  - {after: created, kind: unit, expect: [dispatched], limit: 30s, tell: [owner]}\nprevious: []\nissue-state: []\n"
)

// streamReconcileWakeInterval passes the 30s rule limit while staying below
// the 1m notify wake self-read interval.
const streamReconcileWakeInterval = 31 * time.Second

func streamServiceDB(t *testing.T, h *testkit.Harness) *gorm.DB {
	t.Helper()
	return testkit.Resolve[speeddb.Database](h).DB()
}

func streamLatest(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	latest, err := h.ChangelogLog().Latest(streamServiceDB(t, h), streamNotificationsName)
	if err != nil {
		t.Fatalf("reading latest position of %q: %v", streamNotificationsName, err)
	}
	return latest
}

func streamRead(t *testing.T, h *testkit.Harness, after int64) (changelog.Page, error) {
	t.Helper()
	return h.ChangelogLog().Read(streamServiceDB(t, h), streamNotificationsName, after, 10)
}

func streamReadEntries(t *testing.T, h *testkit.Harness, after int64) []changelog.Entry {
	t.Helper()
	page, err := streamRead(t, h, after)
	if err != nil {
		t.Fatalf("reading entries of %q after %d: %v", streamNotificationsName, after, err)
	}
	return page.Entries
}

func streamNotificationsSequence(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	var rows []struct {
		Seq int64 `gorm:"column:seq"`
	}
	if err := streamServiceDB(t, h).Raw(
		`SELECT seq FROM sqlite_sequence WHERE name = 'notifications'`,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading notifications sqlite_sequence: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("notifications sqlite_sequence rows = %d, want 1", len(rows))
	}
	return rows[0].Seq
}

func streamMaxNumber(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	var max int64
	if err := streamServiceDB(t, h).Raw(
		`SELECT COALESCE(MAX(number), 0) FROM notifications`,
	).Scan(&max).Error; err != nil {
		t.Fatalf("reading max notification number: %v", err)
	}
	return max
}

func streamNotificationNumbers(t *testing.T, h *testkit.Harness) []int64 {
	t.Helper()
	var numbers []int64
	if err := streamServiceDB(t, h).Raw(
		`SELECT number FROM notifications ORDER BY number ASC`,
	).Scan(&numbers).Error; err != nil {
		t.Fatalf("reading notification numbers: %v", err)
	}
	return numbers
}

func streamTableCount(t *testing.T, h *testkit.Harness, table string) int64 {
	t.Helper()
	var count int64
	if err := streamServiceDB(t, h).Raw(`SELECT count(*) FROM ` + table).Scan(&count).Error; err != nil {
		t.Fatalf("counting %s: %v", table, err)
	}
	return count
}

func streamInsertLegacyNotifications(t *testing.T, h *testkit.Harness, count, keep int64) {
	t.Helper()
	at := h.Clock().Now().UTC().Format(time.RFC3339)
	err := dbtx.Write(t.Context(), streamServiceDB(t, h), func(tx *gorm.DB) error {
		for number := int64(1); number <= count; number++ {
			if err := tx.Exec(
				`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at)
				 VALUES (?, 0, 0, 'unit-landed', ?, 'legacy', '{}', ?)`,
				number, at, at,
			).Error; err != nil {
				return err
			}
		}
		if keep < count {
			return tx.Exec(`DELETE FROM notifications WHERE number > ?`, keep).Error
		}
		return nil
	})
	if err != nil {
		t.Fatalf("inserting legacy notifications 1..%d and deleting above %d: %v", count, keep, err)
	}
}

func streamStartLegacyHarness(t *testing.T, count, keep int64, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	all := []testkit.Option{testkit.UpTo(notify.ModuleName)}
	all = append(all, opts...)
	h := startHarness(t, all...)
	streamInsertLegacyNotifications(t, h, count, keep)
	return h
}

func streamTaskWithKeeper(t *testing.T, h *testkit.Harness, owner, assignee *testkit.FakeSession, title string) string {
	t.Helper()
	taskID, _ := scene.Task(t, h, project, owner, title)
	scene.NewUnit(t, h, project, owner, owner, scene.Options{
		Title:  title + " keeper",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	return taskID
}

func streamLandOneNotice(t *testing.T, h *testkit.Harness, owner, assignee *testkit.FakeSession, parent, title string, after int64) testkit.Notification {
	t.Helper()
	unit := scene.NewUnit(t, h, project, owner, assignee, scene.Options{
		Title:  title,
		Parent: parent,
		Until:  ledger.EventBoarded,
	})
	unit.To(ledger.EventLanded)
	got := scene.Received(t, h, assignee, after)
	if len(got) != 1 {
		t.Fatalf("assignee received %s after landing %q, want exactly one notice", describeNotifications(got), title)
	}
	notice := got[0]
	if notice.Event != recipients.EventUnitLanded {
		t.Fatalf("notice event = %q, want %q", notice.Event, recipients.EventUnitLanded)
	}
	assertItem(t, notice, unit.ID)
	return notice
}

func streamSessionID(t *testing.T, h *testkit.Harness, name string) session.SessionID {
	t.Helper()
	var id int64
	if err := streamServiceDB(t, h).Raw(`SELECT id FROM sessions WHERE name = ?`, name).Scan(&id).Error; err != nil || id == 0 {
		t.Fatalf("reading session ID for %q = %d, err %v", name, id, err)
	}
	return session.SessionID(id)
}

func streamSessionWithPeersAddress(t *testing.T, h *testkit.Harness, name, address string) *testkit.FakeSession {
	t.Helper()
	s := h.Connect("stream-" + name + "-key")
	s.Do(t, "session.register", map[string]any{
		"name":          name,
		"takeover":      true,
		"project":       project,
		"directory":     h.Repo(project).Path(),
		"peers_address": address,
	}, nil)
	return s
}

func streamAwaitPeersRegistration(t *testing.T, h *testkit.Harness, fake *testkit.FakePeers) {
	t.Helper()
	h.WaitFor("peers registration listing", func() bool {
		return len(fake.Listed()) > 0
	})
	h.Settle()
}

func streamRequireNoPublishedHook(t *testing.T, h *testkit.Harness) {
	t.Helper()
	if _, ok := reflect.TypeOf((*notify.Service)(nil)).Elem().MethodByName("Published"); ok {
		t.Fatal("notify.Service still exposes Published")
	}
	service := testkit.Resolve[notify.Service](h)
	if _, ok := reflect.TypeOf(service).MethodByName("Published"); ok {
		t.Fatalf("resolved notify service %T still exposes Published", service)
	}
}

func streamWakeMessage(number int64) string {
	return fmt.Sprintf(streamWakeMessageFormat, number, number)
}

// TestNotifyStream covers the cross-layer notify stream behavior described by
// design-testing.md: upgrade continuation from sqlite_sequence, continuation
// redo across restarts including cleaned log entries, rollback and delayed
// shelving transactions, and wake signals driven by Log.Changed.
func TestNotifyStream(t *testing.T) {
	t.Run("upgrade continuation", func(t *testing.T) {
		const count, keep = int64(10), int64(7)
		h := streamStartLegacyHarness(t, count, keep)
		if got := streamNotificationsSequence(t, h); got != count {
			t.Fatalf("notifications sqlite_sequence = %d, want %d", got, count)
		}
		if got := streamMaxNumber(t, h); got != keep {
			t.Fatalf("max notification number = %d, want %d after retention deletion", got, keep)
		}
		if got := streamLatest(t, h); got != 0 {
			t.Fatalf("stream latest before restart = %d, want 0", got)
		}

		h.Restart()
		if got := streamLatest(t, h); got != count {
			t.Fatalf("stream latest after continuation = %d, want %d", got, count)
		}

		architect, engineer := newSessions(t, h)
		taskID := streamTaskWithKeeper(t, h, architect, engineer, "Upgrade continuation task")
		notice := streamLandOneNotice(t, h, architect, engineer, taskID, "Upgrade continuation unit", 0)
		if notice.Number != count+1 {
			t.Fatalf("first notification after upgrade continuation = %d, want %d", notice.Number, count+1)
		}
		if got := streamLatest(t, h); got != count+1 {
			t.Fatalf("stream latest after first notification = %d, want %d", got, count+1)
		}
		if got := streamMaxNumber(t, h); got != count+1 {
			t.Fatalf("max notification number after first notification = %d, want %d", got, count+1)
		}
	})

	t.Run("continuation redo after append", func(t *testing.T) {
		h := streamStartLegacyHarness(t, 10, 7)
		h.Restart()
		if got := streamLatest(t, h); got != 10 {
			t.Fatalf("stream latest after continuation = %d, want 10", got)
		}
		architect, engineer := newSessions(t, h)
		taskID := streamTaskWithKeeper(t, h, architect, engineer, "Continuation redo task")
		first := streamLandOneNotice(t, h, architect, engineer, taskID, "Continuation redo first", 0)
		if first.Number != 11 {
			t.Fatalf("first notification after continuation = %d, want 11", first.Number)
		}

		h.Restart()
		second := streamLandOneNotice(t, h, architect, engineer, taskID, "Continuation redo second", first.Number)
		if second.Number != 12 {
			t.Fatalf("second notification after restart = %d, want 12", second.Number)
		}
		if got := streamLatest(t, h); got != 12 {
			t.Fatalf("stream latest after second notification = %d, want 12", got)
		}

		h.Restart()
		third := streamLandOneNotice(t, h, architect, engineer, taskID, "Continuation redo third", second.Number)
		if third.Number != 13 {
			t.Fatalf("third notification after restart = %d, want 13", third.Number)
		}
		if got := streamLatest(t, h); got != 13 {
			t.Fatalf("stream latest after third notification = %d, want 13", got)
		}
	})

	t.Run("continuation redo without notifications", func(t *testing.T) {
		h := streamStartLegacyHarness(t, 10, 7)
		h.Restart()
		h.Restart()
		h.Restart()
		if got := streamLatest(t, h); got != 10 {
			t.Fatalf("stream latest after repeated restarts = %d, want 10", got)
		}
		if got := streamNotificationsSequence(t, h); got != 10 {
			t.Fatalf("notifications sqlite_sequence after repeated restarts = %d, want 10", got)
		}

		architect, engineer := newSessions(t, h)
		taskID := streamTaskWithKeeper(t, h, architect, engineer, "Continuation idle restarts task")
		notice := streamLandOneNotice(t, h, architect, engineer, taskID, "Continuation idle restarts unit", 0)
		if notice.Number != 11 {
			t.Fatalf("first notification after repeated restarts = %d, want 11", notice.Number)
		}
	})

	t.Run("continuation redo after log cleanup", func(t *testing.T) {
		h := streamStartLegacyHarness(t, 10, 7, testkit.WithConfig(func(c *host.Config) {
			c.Notify.Retention = streamShortRetention
		}))
		h.Restart()
		if got := streamLatest(t, h); got != 10 {
			t.Fatalf("stream latest after continuation = %d, want 10", got)
		}
		architect, engineer := newSessions(t, h)
		taskID := streamTaskWithKeeper(t, h, architect, engineer, "Continuation cleanup task")
		first := streamLandOneNotice(t, h, architect, engineer, taskID, "Continuation cleanup first", 0)
		if first.Number != 11 {
			t.Fatalf("first notification after continuation = %d, want 11", first.Number)
		}
		if got := streamLatest(t, h); got != 11 {
			t.Fatalf("stream latest after first notification = %d, want 11", got)
		}

		time.Sleep(streamCleanupWait)
		h.Restart()
		if got := streamLatest(t, h); got != 11 {
			t.Fatalf("stream latest after retention cleanup = %d, want 11", got)
		}
		page, err := streamRead(t, h, 10)
		if !errors.Is(err, changelog.ErrBeforeFloor) {
			t.Fatalf("Read after 10 after cleanup = page %+v, err %v, want ErrBeforeFloor", page, err)
		}
		if page.Floor != 12 {
			t.Fatalf("Read floor after cleanup = %d, want 12", page.Floor)
		}
		page, err = streamRead(t, h, 11)
		if err != nil {
			t.Fatalf("Read after 11 after cleanup: %v", err)
		}
		if len(page.Entries) != 0 || page.Floor != 12 || page.Next != 11 {
			t.Fatalf("Read after 11 after cleanup = %+v, want empty entries, floor 12 and next 11", page)
		}

		h.Restart()
		if got := streamLatest(t, h); got != 11 {
			t.Fatalf("stream latest after second restart = %d, want 11", got)
		}
		second := streamLandOneNotice(t, h, architect, engineer, taskID, "Continuation cleanup second", first.Number)
		if second.Number != 12 {
			t.Fatalf("notification after cleaned log = %d, want 12", second.Number)
		}
		if got := streamLatest(t, h); got != 12 {
			t.Fatalf("stream latest after notification = %d, want 12", got)
		}
	})

	t.Run("same transaction rollback", func(t *testing.T) {
		h := startHarness(t, testkit.UpTo(notify.ModuleName))
		h.Session(project, "engineer-stream-rollback")
		recipient := streamSessionID(t, h, "engineer-stream-rollback")
		svc := testkit.Resolve[notify.Service](h)
		notice := notify.Notice{
			Event:      recipients.EventUnitLanded,
			Text:       "rolled back stream notification",
			Recipients: []session.SessionID{recipient},
		}
		rollback := errors.New("roll back notification publish")
		var number int64
		err := dbtx.Write(t.Context(), streamServiceDB(t, h), func(tx *gorm.DB) error {
			var publishErr error
			number, publishErr = svc.Publish(tx, notice)
			if publishErr != nil {
				return publishErr
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("transaction error = %v, want %v", err, rollback)
		}
		if number != 1 {
			t.Fatalf("Publish inside rolled-back transaction returned %d, want 1", number)
		}
		if got := streamLatest(t, h); got != 0 {
			t.Fatalf("stream latest after rollback = %d, want 0", got)
		}
		if entries := streamReadEntries(t, h, 0); len(entries) != 0 {
			t.Fatalf("stream entries after rollback = %+v, want none", entries)
		}
		if got := streamTableCount(t, h, "notifications"); got != 0 {
			t.Fatalf("notifications rows after rollback = %d, want 0", got)
		}
		if got := streamTableCount(t, h, "notification_recipients"); got != 0 {
			t.Fatalf("notification_recipients rows after rollback = %d, want 0", got)
		}

		var next int64
		if err := dbtx.Write(t.Context(), streamServiceDB(t, h), func(tx *gorm.DB) error {
			var publishErr error
			next, publishErr = svc.Publish(tx, notice)
			return publishErr
		}); err != nil {
			t.Fatalf("Publish after rollback: %v", err)
		}
		if next != 1 {
			t.Fatalf("Publish after rollback returned %d, want 1", next)
		}
		if got := streamLatest(t, h); got != 1 {
			t.Fatalf("stream latest after retry = %d, want 1", got)
		}
		entries := streamReadEntries(t, h, 0)
		if len(entries) != 1 || entries[0].Position != 1 {
			t.Fatalf("stream entries after retry = %+v, want one at position 1", entries)
		}
		if got := streamNotificationNumbers(t, h); len(got) != 1 || got[0] != 1 {
			t.Fatalf("notification numbers after retry = %v, want [1]", got)
		}
	})

	t.Run("delayed shelving retry", func(t *testing.T) {
		blocker := newNotificationEventBlocker(recipients.EventUnitLanded)
		h := startHarness(t,
			testkit.UpTo(notify.ModuleName),
			testkit.WithConfig(func(c *host.Config) {
				c.External.PollInterval = 5 * time.Minute
				c.Reconcile.Interval = 5 * time.Minute
			}),
			testkit.WithPlugins(blocker.Plugin()),
		)
		architect, engineer := newSessions(t, h)
		unit := scene.NewUnit(t, h, project, architect, engineer, scene.Options{
			Title: "Delayed shelving retry unit",
			Until: ledger.EventBoarded,
		})
		h.Settle()

		blocker.Arm()
		unit.To(ledger.EventLanded)
		if !blocker.Fired() {
			t.Fatal("unit-landed notification blocker did not fire")
		}
		h.Elapse(10 * time.Minute)
		h.Elapse(5 * time.Minute)
		rows := readShelvedChanges(t, h)
		if len(rows) != 1 {
			t.Fatalf("shelved rows after landing failure = %+v, want one row", rows)
		}

		blocker.Disarm()
		h.Elapse(time.Hour)
		if rows := readShelvedChanges(t, h); len(rows) != 0 {
			t.Fatalf("shelved rows after successful retry = %+v, want none", rows)
		}
		engineerNotices := scene.Received(t, h, engineer, 0)
		architectNotices := scene.Received(t, h, architect, 0)
		if len(engineerNotices) != 1 || len(architectNotices) != 1 {
			t.Fatalf("after retry engineer received %s and architect received %s, want one each",
				describeNotifications(engineerNotices), describeNotifications(architectNotices))
		}
		landedNotice := engineerNotices[0]
		endedNotice := architectNotices[0]
		if landedNotice.Event != recipients.EventUnitLanded || endedNotice.Event != recipients.EventUnitEnded {
			t.Fatalf("retry events = %q and %q, want %q and %q",
				landedNotice.Event, endedNotice.Event, recipients.EventUnitLanded, recipients.EventUnitEnded)
		}
		assertItem(t, landedNotice, unit.ID)
		assertItem(t, endedNotice, unit.ID)
		assertRecipients(t, landedNotice, "engineer-1")
		assertRecipients(t, endedNotice, "architect-a")
		assertDelayed(t, landedNotice, true)
		assertDelayed(t, endedNotice, true)

		numbers := []int64{landedNotice.Number, endedNotice.Number}
		sort.Slice(numbers, func(i, j int) bool { return numbers[i] < numbers[j] })
		if numbers[0] <= 0 || numbers[1] != numbers[0]+1 {
			t.Fatalf("delayed notification numbers = %v, want consecutive ascending numbers", numbers)
		}
		if got := streamLatest(t, h); got != numbers[1] {
			t.Fatalf("stream latest after delayed retry = %d, want %d", got, numbers[1])
		}
		entries := streamReadEntries(t, h, 0)
		if len(entries) != 2 || entries[0].Position != numbers[0] || entries[1].Position != numbers[1] {
			t.Fatalf("stream entries after delayed retry = %+v, want positions %v", entries, numbers)
		}
	})

	t.Run("changed wakes peers for processor", func(t *testing.T) {
		fake := &testkit.FakePeers{}
		h := startHarness(t, testkit.UpTo(notify.ModuleName), testkit.WithPeers(fake))
		const address = "engineer-1@local#stream-processor"
		engineer := streamSessionWithPeersAddress(t, h, "engineer-1", address)
		architect := h.Session(project, "architect-a")
		fake.SetMembers(address)
		fake.SetRegistered(true)
		streamAwaitPeersRegistration(t, h, fake)
		taskID := streamTaskWithKeeper(t, h, architect, engineer, "Processor wake task")
		unit := scene.NewUnit(t, h, project, architect, engineer, scene.Options{
			Title:  "Processor wake unit",
			Parent: taskID,
			Until:  ledger.EventBoarded,
		})
		h.Settle()
		streamRequireNoPublishedHook(t, h)

		unit.To(ledger.EventLanded)
		started := time.Now()
		message := h.WaitPeersMessage("processor notification wake", fake, func(m testkit.PeersMessage) bool {
			return m.Address == address
		})
		if allowance := coretest.Scale(streamChangelogPollInterval); time.Since(started) > allowance {
			t.Fatalf("processor wake arrived after %s, want within %s of the notification commit", time.Since(started), allowance)
		}
		received := scene.Received(t, h, engineer, 0)
		if len(received) != 1 {
			t.Fatalf("engineer received %s after processor publish, want one notice", describeNotifications(received))
		}
		notice := received[0]
		assertItem(t, notice, unit.ID)
		if message.Text != streamWakeMessage(notice.Number) {
			t.Fatalf("wake message = %q, want %q", message.Text, streamWakeMessage(notice.Number))
		}
	})

	t.Run("changed wakes peers for reconcile", func(t *testing.T) {
		fake := &testkit.FakePeers{}
		rulesPath := streamWriteReconcileRules(t)
		h := startHarness(t,
			testkit.UpTo(reconcile.ModuleName),
			testkit.WithRules(rulesPath),
			testkit.WithPeers(fake),
			testkit.WithConfig(func(c *host.Config) {
				c.External.PollInterval = 5 * time.Minute
				c.Reconcile.Interval = streamReconcileWakeInterval
			}),
		)
		const address = "architect-a@local#stream-reconcile"
		architect := streamSessionWithPeersAddress(t, h, "architect-a", address)
		engineer := h.Session(project, "engineer-1")
		fake.SetMembers(address)
		fake.SetRegistered(true)
		streamAwaitPeersRegistration(t, h, fake)
		scene.NewUnit(t, h, project, architect, engineer, scene.Options{
			Title: "Reconcile wake unit",
		})
		h.Settle()
		streamRequireNoPublishedHook(t, h)

		h.Elapse(streamReconcileWakeInterval)
		started := time.Now()
		message := h.WaitPeersMessage("reconcile notification wake", fake, func(m testkit.PeersMessage) bool {
			return m.Address == address
		})
		if allowance := coretest.Scale(streamChangelogPollInterval); time.Since(started) > allowance {
			t.Fatalf("reconcile wake arrived after %s, want within %s of the notification commit", time.Since(started), allowance)
		}
		received := scene.Received(t, h, architect, 0)
		if len(received) != 1 {
			t.Fatalf("architect received %s after reconcile publish, want one anomaly notice", describeNotifications(received))
		}
		notice := received[0]
		if notice.Event != recipients.EventAnomaly {
			t.Fatalf("architect notice event = %q, want %q", notice.Event, recipients.EventAnomaly)
		}
		if message.Text != streamWakeMessage(notice.Number) {
			t.Fatalf("wake message = %q, want %q", message.Text, streamWakeMessage(notice.Number))
		}
	})
}

func streamWriteReconcileRules(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, []byte(streamReconcileWithinRuleFile), 0o600); err != nil {
		t.Fatalf("writing reconcile wake rules: %v", err)
	}
	return path
}
