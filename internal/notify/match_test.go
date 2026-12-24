package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vislake/speed/pkg/changelog"
	mcpevents "github.com/vislake/speed/pkg/mcp/events"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func matchStreamEntry(t *testing.T, position int64, ids ...session.SessionID) changelog.Entry {
	t.Helper()
	internalIDs := make([]int64, len(ids))
	for i, id := range ids {
		internalIDs[i] = int64(id)
	}
	slices.Sort(internalIDs)
	data, err := json.Marshal(struct {
		Recipients []int64 `json:"recipients"`
	}{Recipients: internalIDs})
	if err != nil {
		t.Fatalf("encode stream entry data: %v", err)
	}
	return changelog.Entry{
		Stream:   streamNotifications,
		Position: position,
		Kind:     recipients.EventUnitLanded,
		Data:     data,
		At:       time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
	}
}

func matchRawEntry(position int64, data string) changelog.Entry {
	return changelog.Entry{
		Stream:   streamNotifications,
		Position: position,
		Kind:     recipients.EventUnitLanded,
		Data:     json.RawMessage(data),
		At:       time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
	}
}

func newMatchFixture(t *testing.T) (*pageFixture, *bytes.Buffer) {
	t.Helper()
	f := newPageFixture(t)
	logs := &bytes.Buffer{}
	f.svc.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return f, logs
}

func matchLogLines(logs *bytes.Buffer) []string {
	trimmed := strings.TrimSpace(logs.String())
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func matchPayloadJSON(t *testing.T, payload any) []byte {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal match payload: %v", err)
	}
	return raw
}

// TestMatchFiltersRecipientsAndChannel checks recipient filtering before any
// database access, the closed and displaced checks, and that a matched entry
// renders exactly like notify.events.
func TestMatchFiltersRecipientsAndChannel(t *testing.T) {
	t.Parallel()

	t.Run("renders like notify.events", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.session.putName(2, "architect")

		at := time.Date(2026, 12, 16, 7, 2, 10, 0, time.UTC)
		created := time.Date(2026, 12, 16, 7, 2, 11, 0, time.UTC)
		number := f.seed(t, eventsToolSeed{
			At:        at,
			CreatedAt: created,
			Project:   "stored/app",
			ItemID:    12,
			Item: &storedItem{
				Kind:   ledger.KindUnit,
				Title:  "Use default on truncation",
				Issue:  "stored/app#41",
				Status: "Landed",
			},
			Text:       "landed body",
			Recipients: []session.SessionID{1, 2},
		})
		anomalyNumber := f.seed(t, eventsToolSeed{
			Event:      recipients.EventAnomaly,
			At:         at,
			CreatedAt:  created.Add(time.Second),
			Text:       "anomaly body",
			Anomalies:  []int64{7, 4, 9},
			Recipients: []session.SessionID{1},
		})
		if ext, ok := f.mod.external.(*fakeExternal); ok {
			ext.setGetErr(errors.New("match must not read the current project"))
		}
		anomalyStates := &fakeAnomalyStates{closed: []int64{4, 9}}
		f.mod.SetAnomalyStates(anomalyStates)

		entry := matchStreamEntry(t, number, 1, 2)
		item, ok, err := f.mod.matchEntry(t.Context(), 1, "key", make(chan struct{}), func() bool { return false }, entry)
		if err != nil {
			t.Fatalf("matchEntry: %v", err)
		}
		if !ok {
			t.Fatal("matchEntry ok = false, want true")
		}
		payload, isPayload := item.Payload.(notifyEventPayload)
		if !isPayload {
			t.Fatalf("payload type = %T, want notifyEventPayload", item.Payload)
		}
		if payload.Number != number {
			t.Errorf("payload.Number = %d, want %d", payload.Number, number)
		}
		if payload.Project == nil || *payload.Project != "stored/app" {
			t.Errorf("payload.Project = %v, want stored/app", payload.Project)
		}
		if want := []string{"engineer-1", "architect"}; !slices.Equal(payload.Recipients, want) {
			t.Errorf("payload.Recipients = %v, want %v", payload.Recipients, want)
		}
		if payload.At.Location() != time.Local || !payload.At.Equal(at) {
			t.Errorf("payload.At = %v (%v), want %v in time.Local", payload.At, payload.At.Location(), at)
		}
		if payload.DetailsOmitted {
			t.Error("payload.DetailsOmitted = true for a small payload")
		}
		if item.ID != eventID(number, created) {
			t.Errorf("item.ID = %q, want %q", item.ID, eventID(number, created))
		}
		if calls, _, _ := anomalyStates.snapshot(); calls != 0 {
			t.Errorf("Closed calls for non-anomaly match = %d, want 0", calls)
		}

		f.session.putName(1, "engineer-renamed")
		f.session.putName(2, "architect-renamed")
		out := f.events(t, 0)
		if len(out.Notifications) != 2 {
			t.Fatalf("notify.events returned %d notifications, want 2", len(out.Notifications))
		}
		closedAfterEvents, _, _ := anomalyStates.snapshot()
		if closedAfterEvents != 1 {
			t.Errorf("Closed calls after notify.events = %d, want 1", closedAfterEvents)
		}

		before := dbtest.Dump(t, f.db)
		f.logs.Reset()

		renamed, ok, err := f.mod.matchEntry(t.Context(), 1, "key", make(chan struct{}), func() bool { return false }, entry)
		if err != nil || !ok {
			t.Fatalf("matchEntry after rename = (%+v, %v, %v), want ok", renamed, ok, err)
		}
		renamedPayload, isPayload := renamed.Payload.(notifyEventPayload)
		if !isPayload {
			t.Fatalf("renamed payload type = %T, want notifyEventPayload", renamed.Payload)
		}
		if want := []string{"engineer-renamed", "architect-renamed"}; !slices.Equal(renamedPayload.Recipients, want) {
			t.Errorf("renamed recipients = %v, want %v", renamedPayload.Recipients, want)
		}
		if calls, _, _ := anomalyStates.snapshot(); calls != closedAfterEvents {
			t.Errorf("Closed calls after non-anomaly match = %d, want %d", calls, closedAfterEvents)
		}

		anomalyEntry := matchStreamEntry(t, anomalyNumber, 1)
		anomalyItem, ok, err := f.mod.matchEntry(t.Context(), 1, "key", make(chan struct{}), func() bool { return false }, anomalyEntry)
		if err != nil || !ok {
			t.Fatalf("anomaly matchEntry = (%+v, %v, %v), want ok", anomalyItem, ok, err)
		}
		anomalyPayload, isPayload := anomalyItem.Payload.(notifyEventPayload)
		if !isPayload {
			t.Fatalf("anomaly payload type = %T, want notifyEventPayload", anomalyItem.Payload)
		}
		if want := []int64{4, 9}; !slices.Equal(anomalyPayload.ClosedAnomalies, want) {
			t.Errorf("anomaly ClosedAnomalies = %v, want %v", anomalyPayload.ClosedAnomalies, want)
		}
		if calls, _, _ := anomalyStates.snapshot(); calls != closedAfterEvents+1 {
			t.Errorf("Closed calls after anomaly match = %d, want %d", calls, closedAfterEvents+1)
		}

		if len(matchLogLines(f.logs)) != 0 {
			t.Errorf("successful match logged errors: %q", f.logs.String())
		}
		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("matchEntry changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}

		wantNumbers := []int64{number, anomalyNumber}
		matchedPayloads := map[int64][]byte{
			number:        matchPayloadJSON(t, renamedPayload),
			anomalyNumber: matchPayloadJSON(t, anomalyPayload),
		}
		for i, wantNumber := range wantNumbers {
			notification := out.Notifications[i]
			if notification.Number != wantNumber {
				t.Fatalf("notify.events notification %d number = %d, want %d", i, notification.Number, wantNumber)
			}
			eventsJSON, err := json.Marshal(notification)
			if err != nil {
				t.Fatalf("marshal notify.events notification %d: %v", wantNumber, err)
			}
			if got := matchedPayloads[wantNumber]; !bytes.Equal(got, eventsJSON) {
				t.Errorf("match payload for %d:\n got: %s\nwant: %s", wantNumber, got, eventsJSON)
			}
		}
	})

	t.Run("recipient absent skips without read or log", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		m := &module{logger: slog.New(slog.NewTextHandler(&logs, nil))}
		item, ok, err := m.matchEntry(t.Context(), 1, "key", nil, func() bool { return false }, matchRawEntry(9, `{"recipients":[2,3]}`))
		if err != nil || ok || item.ID != "" || item.Payload != nil {
			t.Errorf("matchEntry = (%+v, %v, %v), want skipped without error", item, ok, err)
		}
		if len(matchLogLines(&logs)) != 0 {
			t.Errorf("recipient absent logged errors: %q", logs.String())
		}
	})

	t.Run("closed subscription or displaced channel skips before database", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		m := &module{logger: slog.New(slog.NewTextHandler(&logs, nil))}

		displaced := make(chan struct{})
		close(displaced)
		item, ok, err := m.matchEntry(t.Context(), 1, "key", displaced, func() bool { return false }, matchRawEntry(9, `{"recipients":[1]}`))
		if err != nil || ok || item.ID != "" || item.Payload != nil {
			t.Errorf("displaced matchEntry = (%+v, %v, %v), want skipped", item, ok, err)
		}

		item, ok, err = m.matchEntry(t.Context(), 1, "key", make(chan struct{}), func() bool { return true }, matchRawEntry(9, `{"recipients":[1]}`))
		if err != nil || ok || item.ID != "" || item.Payload != nil {
			t.Errorf("closed matchEntry = (%+v, %v, %v), want skipped", item, ok, err)
		}

		item, ok, err = m.matchEntry(t.Context(), 1, "key", make(chan struct{}), func() bool { return true }, matchRawEntry(9, `{`))
		if err != nil || ok || item.ID != "" || item.Payload != nil {
			t.Errorf("closed malformed matchEntry = (%+v, %v, %v), want skipped", item, ok, err)
		}
		if len(matchLogLines(&logs)) != 0 {
			t.Errorf("closed match logged errors: %q", logs.String())
		}
	})

	t.Run("nil displaced channel is open", func(t *testing.T) {
		t.Parallel()
		f, _ := newMatchFixture(t)
		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		number := f.insert(t, pageInsert{
			Event:      recipients.EventUnitLanded,
			Text:       "body",
			Recipients: []session.SessionID{7},
		})
		item, ok, err := f.svc.matchEntry(t.Context(), 7, "key", nil, nil, matchStreamEntry(t, number, 7))
		if err != nil || !ok {
			t.Fatalf("matchEntry with nil channel/closed = (%+v, %v, %v), want ok", item, ok, err)
		}
	})
}

// TestMatchSkipsMalformedRecipientsAndDeletedRow checks the skip classification:
// malformed recipient data is logged with its position, a deleted notification
// row is silent, and neither reads the notification table twice or writes.
func TestMatchSkipsMalformedRecipientsAndDeletedRow(t *testing.T) {
	t.Parallel()

	t.Run("malformed recipients logged and skipped", func(t *testing.T) {
		t.Parallel()
		f, logs := newMatchFixture(t)
		f.svc.db = nil
		cases := []struct {
			name string
			data string
		}{
			{name: "invalid JSON", data: `{"recipients":[`},
			{name: "missing key", data: `{"other":1}`},
			{name: "null recipients", data: `{"recipients":null}`},
			{name: "wrong element type", data: `{"recipients":["7"]}`},
		}
		for i, tc := range cases {
			logs.Reset()
			position := int64(40 + i)
			item, ok, err := f.svc.matchEntry(t.Context(), 7, "key", make(chan struct{}), func() bool { return false }, matchRawEntry(position, tc.data))
			if err != nil {
				t.Errorf("%s: matchEntry error = %v, want nil", tc.name, err)
			}
			if ok {
				t.Errorf("%s: matchEntry ok = true, want false", tc.name)
			}
			if item.ID != "" || item.Payload != nil {
				t.Errorf("%s: matchEntry item = %+v, want zero", tc.name, item)
			}
			lines := matchLogLines(logs)
			if len(lines) != 1 {
				t.Fatalf("%s: log lines = %d (%q), want 1", tc.name, len(lines), logs.String())
			}
			if !strings.Contains(lines[0], "position="+strconv.FormatInt(position, 10)) {
				t.Errorf("%s: log line = %q, want position %d", tc.name, lines[0], position)
			}
			if !strings.Contains(lines[0], "error=") {
				t.Errorf("%s: log line = %q, want error text", tc.name, lines[0])
			}
		}
		if calls := f.session.namesCallCount(); calls != 0 {
			t.Errorf("Names calls = %d, want 0", calls)
		}
	})

	t.Run("deleted notification row skipped silently", func(t *testing.T) {
		t.Parallel()
		f, logs := newMatchFixture(t)
		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		number := f.insert(t, pageInsert{
			Event:      recipients.EventUnitLanded,
			Text:       "gone",
			Recipients: []session.SessionID{7},
		})
		if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Exec(`DELETE FROM notifications WHERE number = ?`, number).Error
		}); err != nil {
			t.Fatalf("delete notification row: %v", err)
		}

		before := dbtest.Dump(t, f.db)
		for _, position := range []int64{number, 999} {
			logs.Reset()
			item, ok, err := f.svc.matchEntry(t.Context(), 7, "key", make(chan struct{}), func() bool { return false }, matchStreamEntry(t, position, 7))
			if err != nil {
				t.Errorf("position %d: matchEntry error = %v, want nil", position, err)
			}
			if ok {
				t.Errorf("position %d: matchEntry ok = true, want false", position)
			}
			if item.ID != "" || item.Payload != nil {
				t.Errorf("position %d: matchEntry item = %+v, want zero", position, item)
			}
			if lines := matchLogLines(logs); len(lines) != 0 {
				t.Errorf("position %d: deleted row logged %q, want no error log", position, logs.String())
			}
		}
		if calls := f.session.namesCallCount(); calls != 0 {
			t.Errorf("Names calls = %d, want 0", calls)
		}
		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("skipped match changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}

// TestMatchReturnsReadAndRenderErrors checks that read, name and anomaly state
// errors are logged with the entry position and returned unchanged for retry.
func TestMatchReturnsReadAndRenderErrors(t *testing.T) {
	t.Parallel()

	assertMatchError := func(t *testing.T, logs *bytes.Buffer, position int64, err, wantErr error, wantText string) {
		t.Helper()
		if err == nil {
			t.Fatal("matchEntry returned nil error, want error")
		}
		if wantErr != nil && !errors.Is(err, wantErr) {
			t.Errorf("matchEntry error = %v, want %v", err, wantErr)
		}
		if wantText != "" && !strings.Contains(err.Error(), wantText) {
			t.Errorf("matchEntry error = %q, want text %q", err, wantText)
		}
		if errors.Is(err, mcpevents.ErrEnded) || errors.Is(err, mcpevents.ErrInvalidArguments) {
			t.Errorf("matchEntry error = %v must not wrap events.ErrEnded or ErrInvalidArguments", err)
		}
		lines := matchLogLines(logs)
		if len(lines) != 1 {
			t.Fatalf("log lines = %d (%q), want 1", len(lines), logs.String())
		}
		line := lines[0]
		if !strings.Contains(line, "position="+strconv.FormatInt(position, 10)) {
			t.Errorf("log line = %q, want position %d", line, position)
		}
		if !strings.Contains(line, "error=") {
			t.Errorf("log line = %q, want error text", line)
		}
		if wantText != "" && !strings.Contains(line, wantText) {
			t.Errorf("log line = %q, want error text %q", line, wantText)
		}
	}

	t.Run("closed database", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		db := dbtest.Open(t)
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("database handle: %v", err)
		}
		if closeErr := sqlDB.Close(); closeErr != nil {
			t.Fatalf("close database: %v", closeErr)
		}
		m := &module{db: db, logger: slog.New(slog.NewTextHandler(&logs, nil))}
		item, ok, err := m.matchEntry(t.Context(), 7, "key", nil, func() bool { return false }, matchStreamEntry(t, 12, 7))
		if ok || item.ID != "" || item.Payload != nil {
			t.Errorf("closed database matchEntry item = (%+v, %v), want zero/false", item, ok)
		}
		assertMatchError(t, &logs, 12, err, nil, "")
	})

	t.Run("query error inside read transaction", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		db := dbtest.Open(t)
		m := &module{db: db, logger: slog.New(slog.NewTextHandler(&logs, nil))}
		item, ok, err := m.matchEntry(t.Context(), 7, "key", nil, func() bool { return false }, matchStreamEntry(t, 13, 7))
		if ok || item.ID != "" || item.Payload != nil {
			t.Errorf("query error matchEntry item = (%+v, %v), want zero/false", item, ok)
		}
		assertMatchError(t, &logs, 13, err, nil, "notifications")
	})

	t.Run("render errors", func(t *testing.T) {
		t.Parallel()
		f, logs := newMatchFixture(t)
		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		number := f.insert(t, pageInsert{
			Event:      recipients.EventUnitLanded,
			Text:       "body",
			Recipients: []session.SessionID{7},
		})
		anomalyNumber := f.insert(t, pageInsert{
			Event:      recipients.EventAnomaly,
			Text:       "anomaly",
			Data:       storedData{Anomalies: []int64{4}},
			Recipients: []session.SessionID{7},
		})
		before := dbtest.Dump(t, f.db)

		namesErr := errors.New("names lookup failed")
		f.session.setNamesErr(namesErr)
		logs.Reset()
		item, ok, err := f.svc.matchEntry(t.Context(), 7, "key", nil, func() bool { return false }, matchStreamEntry(t, number, 7))
		if ok || item.ID != "" || item.Payload != nil {
			t.Errorf("Names error matchEntry item = (%+v, %v), want zero/false", item, ok)
		}
		assertMatchError(t, logs, number, err, namesErr, namesErr.Error())

		f.session.setNamesErr(nil)
		f.session.setNames(map[session.SessionID]string{8: "architect"})
		logs.Reset()
		item, ok, err = f.svc.matchEntry(t.Context(), 7, "key", nil, func() bool { return false }, matchStreamEntry(t, number, 7))
		if ok || item.ID != "" || item.Payload != nil {
			t.Errorf("missing name matchEntry item = (%+v, %v), want zero/false", item, ok)
		}
		assertMatchError(t, logs, number, err, nil, "has no name")

		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		closedErr := errors.New("anomaly closed lookup failed")
		f.svc.SetAnomalyStates(&fakeAnomalyStates{err: closedErr})
		logs.Reset()
		item, ok, err = f.svc.matchEntry(t.Context(), 7, "key", nil, func() bool { return false }, matchStreamEntry(t, anomalyNumber, 7))
		if ok || item.ID != "" || item.Payload != nil {
			t.Errorf("Closed error matchEntry item = (%+v, %v), want zero/false", item, ok)
		}
		assertMatchError(t, logs, anomalyNumber, err, closedErr, closedErr.Error())

		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("failed matchEntry changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}

// TestMatchEventIDAndPayload checks the stable event ID, saved created_at,
// recreated notifications and the 16 KiB payload trimming wiring.
func TestMatchEventIDAndPayload(t *testing.T) {
	t.Parallel()
	f, logs := newMatchFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})

	at := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	createdAt := time.Date(2026, 12, 17, 9, 30, 1, 123456789, time.FixedZone("CST", 8*3600))
	number := f.insert(t, pageInsert{
		Number:     5,
		Event:      recipients.EventUnitLanded,
		At:         at,
		Text:       "small body",
		Data:       storedData{Project: "example/app"},
		CreatedAt:  createdAt,
		Recipients: []session.SessionID{7},
	})
	if number != 5 {
		t.Fatalf("inserted number = %d, want 5", number)
	}
	entry := matchStreamEntry(t, number, 7)
	entry.At = at.Add(-time.Hour)

	item, ok, err := f.svc.matchEntry(t.Context(), 7, "key", make(chan struct{}), func() bool { return false }, entry)
	if err != nil || !ok {
		t.Fatalf("matchEntry = (%+v, %v, %v), want ok", item, ok, err)
	}
	wantID := fmt.Sprintf("%d-%d", number, createdAt.UTC().UnixNano())
	if item.ID != wantID {
		t.Errorf("item.ID = %q, want %q", item.ID, wantID)
	}
	if item.ID == "" {
		t.Fatal("item.ID is empty")
	}
	payload, isPayload := item.Payload.(notifyEventPayload)
	if !isPayload {
		t.Fatalf("payload type = %T, want notifyEventPayload", item.Payload)
	}
	if payload.DetailsOmitted {
		t.Error("small payload DetailsOmitted = true, want false")
	}
	if payload.Text != "small body" {
		t.Errorf("payload.Text = %q, want small body", payload.Text)
	}
	if raw := matchPayloadJSON(t, payload); bytes.Contains(raw, []byte("details_omitted")) {
		t.Errorf("small payload JSON = %s, must omit details_omitted", raw)
	}

	again, ok, err := f.svc.matchEntry(t.Context(), 7, "key", make(chan struct{}), func() bool { return false }, entry)
	if err != nil || !ok {
		t.Fatalf("repeated matchEntry = (%+v, %v, %v), want ok", again, ok, err)
	}
	if again.ID != item.ID {
		t.Errorf("repeated item.ID = %q, want %q", again.ID, item.ID)
	}
	if got, want := matchPayloadJSON(t, again.Payload), matchPayloadJSON(t, item.Payload); !bytes.Equal(got, want) {
		t.Errorf("repeated payload = %s, want %s", got, want)
	}

	newCreatedAt := createdAt.Add(time.Second)
	if writeErr := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if deleteErr := tx.Exec(`DELETE FROM notification_recipients WHERE number = ?`, number).Error; deleteErr != nil {
			return deleteErr
		}
		return tx.Exec(`DELETE FROM notifications WHERE number = ?`, number).Error
	}); writeErr != nil {
		t.Fatalf("delete notification for reload: %v", writeErr)
	}
	if _, insertErr := insertPageRowCommand(t.Context(), f.db, pageInsert{
		Number:     number,
		Event:      recipients.EventUnitLanded,
		At:         at,
		Text:       "recreated body",
		CreatedAt:  newCreatedAt,
		Recipients: []session.SessionID{7},
	}); insertErr != nil {
		t.Fatalf("reinsert notification: %v", insertErr)
	}
	recreated, ok, err := f.svc.matchEntry(t.Context(), 7, "key", make(chan struct{}), func() bool { return false }, entry)
	if err != nil || !ok {
		t.Fatalf("recreated matchEntry = (%+v, %v, %v), want ok", recreated, ok, err)
	}
	wantNewID := fmt.Sprintf("%d-%d", number, newCreatedAt.UTC().UnixNano())
	if recreated.ID != wantNewID {
		t.Errorf("recreated item.ID = %q, want %q", recreated.ID, wantNewID)
	}
	if recreated.ID == item.ID {
		t.Errorf("recreated item.ID = %q, want different from %q", recreated.ID, item.ID)
	}
	if !strings.HasPrefix(recreated.ID, fmt.Sprintf("%d-", number)) {
		t.Errorf("recreated item.ID = %q, want number prefix %d-", recreated.ID, number)
	}

	longNumber := int64(6)
	f.insert(t, pageInsert{
		Number:     longNumber,
		Event:      recipients.EventUnitLanded,
		At:         at,
		Text:       strings.Repeat("a", 20000),
		CreatedAt:  newCreatedAt.Add(time.Second),
		Recipients: []session.SessionID{7},
	})
	longItem, ok, err := f.svc.matchEntry(t.Context(), 7, "key", make(chan struct{}), func() bool { return false }, matchStreamEntry(t, longNumber, 7))
	if err != nil || !ok {
		t.Fatalf("long matchEntry = (%+v, %v, %v), want ok", longItem, ok, err)
	}
	longPayload, isPayload := longItem.Payload.(notifyEventPayload)
	if !isPayload {
		t.Fatalf("long payload type = %T, want notifyEventPayload", longItem.Payload)
	}
	if !longPayload.DetailsOmitted {
		t.Error("long payload DetailsOmitted = false, want true")
	}
	encoded := matchPayloadJSON(t, longPayload)
	if len(encoded) > eventPayloadLimit {
		t.Errorf("long payload encoded length = %d, want <= %d", len(encoded), eventPayloadLimit)
	}
	if !utf8.ValidString(longPayload.Text) {
		t.Error("trimmed long payload text is not valid UTF-8")
	}
	if !strings.HasPrefix(strings.Repeat("a", 20000), longPayload.Text) {
		t.Error("trimmed long payload text is not a prefix of the original")
	}
	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	var longNotification notifyNotification
	for _, notification := range got.Notifications {
		if notification.Number == longNumber {
			longNotification = notification
			break
		}
	}
	if longNotification.Number != longNumber {
		t.Fatalf("readPage did not return notification %d", longNumber)
	}
	direct, err := trimEventPayload(longNotification)
	if err != nil {
		t.Fatalf("trimEventPayload: %v", err)
	}
	if directJSON, payloadJSON := matchPayloadJSON(t, direct), matchPayloadJSON(t, longPayload); !bytes.Equal(directJSON, payloadJSON) {
		t.Errorf("match trimmed payload = %s, want trimEventPayload %s", payloadJSON, directJSON)
	}

	if len(matchLogLines(logs)) != 0 {
		t.Errorf("successful match logged errors: %q", logs.String())
	}
}

func insertPageRowCommand(ctx context.Context, db *gorm.DB, in pageInsert) (int64, error) {
	var number int64
	err := dbtx.Write(ctx, db, func(tx *gorm.DB) error {
		var insertErr error
		number, insertErr = insertPageRow(tx, in, time.Time{})
		return insertErr
	})
	return number, err
}

// TestMatchConcurrentReadOnly runs many concurrent matches against the real
// SQLite database, checks that their results equal the serial results, and
// leaves the database unchanged.
func TestMatchConcurrentReadOnly(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1", 8: "architect"})
	fake := &fakeAnomalyStates{closed: []int64{4, 9}}
	f.svc.SetAnomalyStates(fake)

	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	const total = 20
	inserts := make([]pageInsert, total)
	entries := make([]changelog.Entry, total)
	for i := range total {
		number := int64(i + 1)
		event := recipients.EventUnitLanded
		data := storedData{Project: "stored/app"}
		ids := []session.SessionID{7}
		if i%4 == 0 {
			event = recipients.EventAnomaly
			data = storedData{Anomalies: []int64{4, 9}}
			ids = []session.SessionID{7, 8}
		}
		inserts[i] = pageInsert{
			Number:     number,
			Event:      event,
			At:         base.Add(time.Duration(i) * time.Minute),
			Text:       fmt.Sprintf("body-%02d", i),
			Data:       data,
			CreatedAt:  base.Add(time.Duration(i) * time.Second),
			Recipients: ids,
		}
		entries[i] = matchStreamEntry(t, number, ids...)
	}
	f.insertAll(t, inserts)

	type result struct {
		ok  bool
		id  string
		raw string
	}
	run := func(entry changelog.Entry) (result, error) {
		item, ok, err := f.svc.matchEntry(t.Context(), 7, "key", make(chan struct{}), func() bool { return false }, entry)
		if err != nil {
			return result{}, err
		}
		raw := ""
		if ok {
			raw = string(matchPayloadJSON(t, item.Payload))
		}
		return result{ok: ok, id: item.ID, raw: raw}, nil
	}

	expected := make([]result, total)
	for i, entry := range entries {
		got, err := run(entry)
		if err != nil {
			t.Fatalf("serial match %d: %v", i, err)
		}
		if !got.ok {
			t.Fatalf("serial match %d skipped, want matched", i)
		}
		expected[i] = got
	}

	before := dbtest.Dump(t, f.db)
	const workers = 8
	const rounds = 3
	results := make([][]result, workers)
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			out := make([]result, 0, total*rounds)
			for round := range rounds {
				for step := range total {
					index := (worker*3 + round*7 + step) % total
					got, err := run(entries[index])
					if err != nil {
						errCh <- fmt.Errorf("worker %d round %d index %d: %w", worker, round, index, err)
						return
					}
					if got != expected[index] {
						errCh <- fmt.Errorf("worker %d round %d index %d result = %+v, want %+v", worker, round, index, got, expected[index])
						return
					}
					out = append(out, got)
				}
			}
			results[worker] = out
		}(worker)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	for worker, out := range results {
		if len(out) != total*rounds {
			t.Errorf("worker %d results = %d, want %d", worker, len(out), total*rounds)
		}
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("concurrent matchEntry changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
