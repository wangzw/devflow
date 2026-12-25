package reconcile

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestContentRecipientsCurrent checks content recipients from roles, event
// registrants, assignee changes, cache sharing, malformed keys and errors.
func TestContentRecipientsCurrent(t *testing.T) {
	t.Parallel()

	t.Run("adds event registrant and follows assignee changes", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := newFakeLedger()
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Owner: 1, Assignee: 2})
		led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindUnit, Owner: 5, Assignee: 6})
		led.putEvents(10,
			ledger.EventRecord{ID: 100, Item: 10, Event: ledger.EventSubmitted, By: 3},
			ledger.EventRecord{ID: 101, Item: 10, Event: ledger.EventSubmitted, By: 4},
			ledger.EventRecord{ID: 102, Item: 10, Event: ledger.EventSubmitted, By: 1},
			ledger.EventRecord{ID: 104, Item: 10, Event: ledger.EventApproved, By: 0},
		)
		led.putEvents(20, ledger.EventRecord{ID: 200, Item: 20, Event: ledger.EventSubmitted, By: 5})
		s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})

		base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		raised := base
		rows := make(map[string]anomalyRow)
		add := func(key, item string, itemID int64, tell string, since time.Time, kind Kind, basis string) anomalyRow {
			row := currentInsertRow(t, db, anomalyRow{
				ProjectID: 1, Kind: kind, Key: key, ItemID: itemIDPointer(ledger.ItemID(itemID)),
				Since: since, Text: item, Tell: tell, RaisedAt: &raised, Basis: basis,
			})
			rows[key] = row
			return row
		}
		add("event/100", "a", 10, listTestTell(t, rules.RoleOwner, rules.RoleAssignee), base, KindContentIncorrect, listTestBasis(t, "missing:reason"))
		add("event/101", "b", 10, listTestTell(t, rules.RoleOwner), base.Add(time.Minute), KindContentIncorrect, listTestBasis(t, "missing:reason"))
		add("event/10", "d", 10, listTestTell(t, rules.RoleOwner), base.Add(2*time.Minute), KindOverdue, listTestBasis(t, "rule"))
		add("event/102", "e", 10, listTestTell(t, rules.RoleOwner), base.Add(3*time.Minute), KindContentIncorrect, listTestBasis(t, "missing:reason"))
		add("event/103", "f", 10, listTestTell(t, rules.RoleOwner), base.Add(4*time.Minute), KindContentIncorrect, listTestBasis(t, "missing:reason"))
		add("event/200", "g", 20, listTestTell(t, rules.RoleOwner, rules.RoleAssignee), base.Add(5*time.Minute), KindContentIncorrect, listTestBasis(t, "missing:reason"))
		add("event/104", "h", 10, listTestTell(t, rules.RoleAssignee), base.Add(6*time.Minute), KindContentIncorrect, listTestBasis(t, "missing:reason"))
		add("bad-key", "i", 10, listTestTell(t, rules.RoleOwner), base.Add(7*time.Minute), KindContentIncorrect, listTestBasis(t, "missing:reason"))

		got, err := s.Current(db, []external.ProjectID{1}, nil)
		if err != nil {
			t.Fatalf("Current: %v", err)
		}
		if len(got) != len(rows) {
			t.Fatalf("Current returned %d anomalies, want %d", len(got), len(rows))
		}
		byID := make(map[AnomalyID]Anomaly, len(got))
		for _, anomaly := range got {
			byID[anomaly.ID] = anomaly
		}
		wantByKey := map[string][]session.SessionID{
			"event/100": {1, 2, 3},
			"event/101": {1, 4},
			"event/10":  {1},
			"event/102": {1},
			"event/103": {1},
			"event/200": {5, 6},
			"event/104": {2},
			"bad-key":   {1},
		}
		for key, want := range wantByKey {
			anomaly := byID[rows[key].ID]
			if !slices.Equal(anomaly.Recipients, want) {
				t.Errorf("recipients for %s = %v, want %v", key, anomaly.Recipients, want)
			}
		}
		eventCalls := gatherCallsByMethod(led.calls, "Events")
		if len(eventCalls) != 2 {
			t.Errorf("ledger.Events calls = %d, want one for item 10 and one for item 20", len(eventCalls))
		}

		led.calls = nil
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Owner: 1, Assignee: 9})
		got, err = s.Current(db, []external.ProjectID{1}, nil)
		if err != nil {
			t.Fatalf("Current after assignee change: %v", err)
		}
		byID = make(map[AnomalyID]Anomaly, len(got))
		for _, anomaly := range got {
			byID[anomaly.ID] = anomaly
		}
		wantByKey = map[string][]session.SessionID{
			"event/100": {1, 3, 9},
			"event/101": {1, 4},
			"event/10":  {1},
			"event/102": {1},
			"event/103": {1},
			"event/200": {5, 6},
			"event/104": {9},
			"bad-key":   {1},
		}
		for key, want := range wantByKey {
			anomaly := byID[rows[key].ID]
			if !slices.Equal(anomaly.Recipients, want) {
				t.Errorf("recipients for %s after assignee change = %v, want %v", key, anomaly.Recipients, want)
			}
		}
		if eventCalls := gatherCallsByMethod(led.calls, "Events"); len(eventCalls) != 2 {
			t.Errorf("ledger.Events calls after assignee change = %d, want 2", len(eventCalls))
		}
	})

	t.Run("event lookup error returns error", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		sentinel := errors.New("events unavailable")
		led := newFakeLedger()
		led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Owner: 1, Assignee: 2})
		led.putEvents(10, ledger.EventRecord{ID: 100, Item: 10, By: 3})
		s := newService(db, newFakeExternal(), led, newFakeSessions(), Options{})
		base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		currentInsertRow(t, db, anomalyRow{
			ProjectID: 1, Kind: KindContentIncorrect, Key: "event/100", ItemID: itemIDPointer(10),
			Since: base, Text: "content", Tell: listTestTell(t, rules.RoleOwner), RaisedAt: &base,
			Basis: listTestBasis(t, "missing:reason"),
		})
		led.failOn("Events", sentinel)
		got, err := s.Current(db, []external.ProjectID{1}, nil)
		if !errors.Is(err, sentinel) {
			t.Fatalf("Current error = %v, want %v", err, sentinel)
		}
		if len(got) != 0 {
			t.Errorf("Current returned %d anomalies on error, want none", len(got))
		}
	})
}

// TestContentRecipientsNotifications checks notifications and Current use the
// current assignee and the event registrant for content anomalies.
func TestContentRecipientsNotifications(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := cpCheckFixture(t, now, 5)
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1, Assignee: 2})
	f.led.putEvents(10,
		ledger.EventRecord{ID: 20, Item: 10, Event: ledger.EventSubmitted, By: 3, At: now.Add(-30 * time.Minute)},
	)
	r := cpRuleSet(rules.Content{Event: ledger.EventSubmitted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner, rules.RoleAssignee}})
	req := checkRequest{Project: 1, Now: now, Rules: r}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("first check: %v", err)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
	}
	if got := noticeRowRecipients(t, notices[0]); !slices.Equal(got, []session.SessionID{1, 2, 3}) {
		t.Errorf("first notice recipients = %v, want [1 2 3]", got)
	}

	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "unit ten", Status: ledger.EventStarted, Owner: 1, Assignee: 4})
	cpAppendEvents(f.led, 10, ledger.EventRecord{ID: 21, Item: 10, Event: ledger.EventSubmitted, By: 5, At: now.Add(-20 * time.Minute)})
	later := now.Add(time.Minute)
	req.Now = later
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("second check: %v", err)
	}
	notices = loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices after second check = %d, want 2: %+v", len(notices), notices)
	}
	if got := noticeRowRecipients(t, notices[1]); !slices.Equal(got, []session.SessionID{1, 4, 5}) {
		t.Errorf("second notice recipients = %v, want [1 4 5]", got)
	}
	if got := noticeRowRecipients(t, notices[0]); !slices.Equal(got, []session.SessionID{1, 2, 3}) {
		t.Errorf("first notice recipients changed to %v, want [1 2 3]", got)
	}

	got, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	keyByID := make(map[AnomalyID]string)
	for _, row := range cpContentRows(loadCheckAnomalies(t, f.db)) {
		if row.ClearedAt == nil {
			keyByID[row.ID] = row.Key
		}
	}
	byKey := make(map[string]Anomaly)
	for _, anomaly := range got {
		if anomaly.Kind != KindContentIncorrect {
			continue
		}
		if key, ok := keyByID[anomaly.ID]; ok {
			byKey[key] = anomaly
		}
	}
	if len(byKey) != 2 {
		t.Fatalf("current content anomalies = %+v, want two", byKey)
	}
	if got := byKey["event/20"].Recipients; !slices.Equal(got, []session.SessionID{1, 3, 4}) {
		t.Errorf("Current event/20 recipients = %v, want [1 3 4]", got)
	}
	if got := byKey["event/21"].Recipients; !slices.Equal(got, []session.SessionID{1, 4, 5}) {
		t.Errorf("Current event/21 recipients = %v, want [1 4 5]", got)
	}
}
