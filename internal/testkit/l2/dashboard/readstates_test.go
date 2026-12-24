package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

type unreadNoticeRow struct {
	Number    int64     `gorm:"column:number"`
	Event     string    `gorm:"column:event"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func unreadSessionNotices(t *testing.T, h *testkit.Harness, name string) []unreadNoticeRow {
	t.Helper()
	var rows []unreadNoticeRow
	if err := h.DB().Raw(
		`SELECT n.number, n.event, n.created_at
		 FROM notifications n
		 JOIN notification_recipients nr ON nr.number = n.number
		 JOIN sessions s ON s.id = nr.session_id
		 WHERE s.name = ?
		 ORDER BY n.number`,
		name,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading notifications for %s: %v", name, err)
	}
	return rows
}

func unreadRequireSessionKeys(t *testing.T, raw []byte) {
	t.Helper()
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decoding dashboard body: %v", err)
	}
	rawSessions, ok := envelope["sessions"]
	if !ok {
		t.Fatal("dashboard response is missing sessions")
	}
	var sessions []json.RawMessage
	if err := json.Unmarshal(rawSessions, &sessions); err != nil {
		t.Fatalf("decoding dashboard sessions: %v", err)
	}
	for i, rawSession := range sessions {
		var session map[string]json.RawMessage
		if err := json.Unmarshal(rawSession, &session); err != nil {
			t.Fatalf("decoding dashboard session %d: %v", i, err)
		}
		for _, key := range []string{"unread", "oldest_unread_at", "oldest_unoffered_at"} {
			if _, present := session[key]; !present {
				t.Fatalf("dashboard session %d is missing %s: %s", i, key, rawSession)
			}
		}
	}
}

func unreadDashboard(t *testing.T, baseURL, project string) dataDashboard {
	t.Helper()
	target := baseURL + "/api/v1/dashboard"
	if project != "" {
		target += "?project=" + url.QueryEscape(project)
	}
	resp, err := http.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s: %v", target, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing %s: %v", target, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %s", target, resp.StatusCode, raw)
	}
	var out dataDashboard
	dataDecodeStrict(t, raw, &out)
	unreadRequireSessionKeys(t, raw)
	return out
}

func unreadRequireTime(t *testing.T, what string, got, want *time.Time) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("%s = %v, want nil", what, *got)
		}
		return
	}
	if got == nil || !got.Equal(*want) {
		t.Fatalf("%s = %v, want %v", what, got, *want)
	}
}

func unreadRequireSession(t *testing.T, entries []dataSessionEntry, name string, unread int, oldestUnread, oldestUnoffered *time.Time) dataSessionEntry {
	t.Helper()
	entry := dataFindSession(t, entries, name)
	if entry.Unread != unread {
		t.Fatalf("%s unread = %d, want %d", name, entry.Unread, unread)
	}
	unreadRequireTime(t, name+" oldest_unread_at", entry.OldestUnreadAt, oldestUnread)
	unreadRequireTime(t, name+" oldest_unoffered_at", entry.OldestUnofferedAt, oldestUnoffered)
	return entry
}

func unreadTimeEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// TestDataSessionUnreadFields checks the dashboard session unread fields from
// real notifications through notifications queries, project filtering and
// retention deletion.
func TestDataSessionUnreadFields(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = time.Hour
		c.Reconcile.Interval = 20 * time.Minute
	}))
	h.Start()
	h.Register(dataApp)
	h.Settle()
	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	h.Session("", "name-only")
	h.Settle()

	heads := h.Repo(dataApp).RemoteHeads()
	commit := heads["main"]
	if commit == "" {
		t.Fatalf("project %q has no main commit: %+v", dataApp, heads)
	}
	for i := range 3 {
		unit := dataCreateItem(t, architect, map[string]any{
			"kind":  "unit",
			"title": fmt.Sprintf("unread unit %d", i),
		})
		dataRecord(t, architect, "dispatched", []int64{unit}, map[string]any{"assignee": "engineer-1"})
		dataRecord(t, architect, "landed", []int64{unit}, map[string]any{"commit": commit})
		dataAdvance(t, h, time.Minute)
	}
	h.Settle()

	notices := unreadSessionNotices(t, h, "engineer-1")
	if len(notices) != 3 {
		t.Fatalf("engineer-1 notifications = %d (%+v), want 3", len(notices), notices)
	}
	for _, notice := range notices {
		if notice.Event != "unit-landed" {
			t.Fatalf("engineer-1 notification %d event = %q, want unit-landed", notice.Number, notice.Event)
		}
	}
	firstAt := notices[0].CreatedAt
	all := unreadDashboard(t, h.URL(), "")
	engineerAll := unreadRequireSession(t, all.Sessions, "engineer-1", 3, &firstAt, &firstAt)
	unreadRequireSession(t, all.Sessions, "name-only", 0, nil, nil)
	filtered := unreadDashboard(t, h.URL(), dataApp)
	engineerFiltered := unreadRequireSession(t, filtered.Sessions, "engineer-1", 3, &firstAt, &firstAt)
	if engineerFiltered.Unread != engineerAll.Unread ||
		!unreadTimeEqual(engineerFiltered.OldestUnreadAt, engineerAll.OldestUnreadAt) ||
		!unreadTimeEqual(engineerFiltered.OldestUnofferedAt, engineerAll.OldestUnofferedAt) {
		t.Fatalf("engineer-1 unread fields with project = %+v, want %+v", engineerFiltered, engineerAll)
	}

	if err := h.DB().Exec(`DELETE FROM notifications WHERE number = ?`, notices[0].Number).Error; err != nil {
		t.Fatalf("deleting notification %d: %v", notices[0].Number, err)
	}
	var recipientRows int64
	if err := h.DB().Raw(`SELECT COUNT(*) FROM notification_recipients WHERE number = ?`, notices[0].Number).Scan(&recipientRows).Error; err != nil {
		t.Fatalf("counting recipients for deleted notification %d: %v", notices[0].Number, err)
	}
	if recipientRows != 0 {
		t.Fatalf("recipients for deleted notification %d = %d, want 0", notices[0].Number, recipientRows)
	}
	remaining := unreadSessionNotices(t, h, "engineer-1")
	if len(remaining) != 2 ||
		remaining[0].Number != notices[1].Number ||
		remaining[1].Number != notices[2].Number {
		t.Fatalf("engineer-1 notifications after delete = %+v, want %d and %d",
			remaining, notices[1].Number, notices[2].Number)
	}
	secondAt := remaining[0].CreatedAt
	afterDelete := unreadDashboard(t, h.URL(), "")
	unreadRequireSession(t, afterDelete.Sessions, "engineer-1", 2, &secondAt, &secondAt)
	unreadRequireSession(t, afterDelete.Sessions, "name-only", 0, nil, nil)

	firstQuery := engineer.Notifications(0)
	if len(firstQuery.Notifications) != 2 || firstQuery.Last != remaining[1].Number {
		t.Fatalf("engineer-1 Notifications(0) = %d notifications with last %d, want 2 with last %d",
			len(firstQuery.Notifications), firstQuery.Last, remaining[1].Number)
	}
	afterOffer := unreadDashboard(t, h.URL(), "")
	unreadRequireSession(t, afterOffer.Sessions, "engineer-1", 2, &secondAt, nil)

	secondQuery := engineer.Notifications(firstQuery.Last)
	if len(secondQuery.Notifications) != 0 {
		t.Fatalf("engineer-1 Notifications(%d) returned %d notifications, want 0",
			firstQuery.Last, len(secondQuery.Notifications))
	}
	afterAck := unreadDashboard(t, h.URL(), "")
	unreadRequireSession(t, afterAck.Sessions, "engineer-1", 0, nil, nil)
}
