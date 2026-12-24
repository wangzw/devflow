package notices

import (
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
		if len(beyond.Notifications) != 3 {
			t.Fatalf("notify.events after %d returned %d notifications, want all 3", afterMax, len(beyond.Notifications))
		}
		for i, notice := range beyond.Notifications {
			if notice.Number != first+int64(i) {
				t.Fatalf("notify.events after %d notification %d number = %d, want %d",
					afterMax, i, notice.Number, first+int64(i))
			}
		}
		if beyond.Last == nil || *beyond.Last != first+2 || beyond.More != nil {
			t.Fatalf("notify.events after %d last=%v more=%v, want %d and no more",
				afterMax, beyond.Last, beyond.More, first+2)
		}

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
