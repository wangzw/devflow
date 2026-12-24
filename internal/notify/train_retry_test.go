package notify

import (
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/train"
)

func trainRetryTargetEvent(t *testing.T, id int64, eventType string, at time.Time, actor session.SessionID) train.SourceEvent {
	t.Helper()
	return train.SourceEvent{
		ID:             id,
		Project:        2,
		Target:         "main",
		Type:           eventType,
		At:             at,
		Payload:        handleData(t, trainHandlePayload(eventType)),
		ActorSessionID: actor,
	}
}

func trainRetrySegmentEvent(t *testing.T, id int64, eventType string, segmentID int64, at time.Time, branch, head string, segmentSession, actor session.SessionID) train.SourceEvent {
	t.Helper()
	payload := trainHandlePayload(eventType)
	switch p := payload.(type) {
	case train.SegmentFailedPayload:
		p.SegmentID = segmentID
		payload = p
	case train.SegmentVoidedPayload:
		p.SegmentID = segmentID
		payload = p
	case train.SegmentBlockedPayload:
		p.SegmentID = segmentID
		payload = p
	}
	return train.SourceEvent{
		ID:               id,
		Project:          2,
		Target:           "main",
		Type:             eventType,
		At:               at,
		Payload:          handleData(t, payload),
		SegmentID:        segmentID,
		SegmentBranch:    branch,
		SegmentHead:      head,
		SegmentSessionID: segmentSession,
		ActorSessionID:   actor,
	}
}

type trainRetryNoticeRow struct {
	Number    int64     `gorm:"column:number"`
	ProjectID int64     `gorm:"column:project_id"`
	ItemID    int64     `gorm:"column:item_id"`
	Event     string    `gorm:"column:event"`
	Text      string    `gorm:"column:text"`
	Data      string    `gorm:"column:data"`
	At        time.Time `gorm:"column:at"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

// TestTrainShelvedRetryResolvesEventAndDelayedMetadata checks retried train events are recomputed from current state and saved with train and delayed metadata.
func TestTrainShelvedRetryResolvesEventAndDelayedMetadata(t *testing.T) {
	t.Run("segment event recomputes current state and marks delayed", func(t *testing.T) {
		e := newProcessorEnv(t)
		eventAt := e.base.Add(-2 * time.Hour)
		e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		old := trainHandleUnit(12, 41, "Old title", 30, 40)
		e.led.putItem(old)
		e.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, old.ID)
		ev := trainRetrySegmentEvent(t, 71, "segment_failed", 31, eventAt, trainHandleBranch, trainHandleHead, 50, 0)
		fm := &fakeTrainManager{}
		fm.putEvent(ev)
		seedProcessorShelved(t, e.db, ShelvedChange{
			Project:       2,
			Source:        streamTrain,
			Seq:           71,
			Attempts:      2,
			LastError:     "old failure",
			FirstFailedAt: e.base.Add(-3 * time.Hour),
			LastFailedAt:  e.base.Add(-30 * time.Minute),
		})
		e.setPosition(t, streamTrain, 71)
		updated := trainHandleUnit(12, 41, "New title", 60, 50)
		e.led.putItem(updated)

		m := e.newTrainModule(fm)
		p := newProcessor(m, newHandler(m))
		var hookCalls, hookedNotices, hookedDelayed, hookedShelved int
		var hookErr error
		observePublished(t, func() {
			hookCalls++
			if err := e.db.Raw("SELECT count(*) FROM notifications").Scan(&hookedNotices).Error; err != nil {
				hookErr = err
				return
			}
			if err := e.db.Raw(`SELECT count(*) FROM notifications WHERE data LIKE '%"delayed":true%'`).Scan(&hookedDelayed).Error; err != nil {
				hookErr = err
				return
			}
			if err := e.db.Raw("SELECT count(*) FROM notify_shelved").Scan(&hookedShelved).Error; err != nil {
				hookErr = err
			}
		})
		if err := p.runShelvedRetries(t.Context()); err != nil {
			t.Fatalf("runShelvedRetries: %v", err)
		}
		if hookCalls != 1 || hookErr != nil {
			t.Fatalf("Published calls = %d, observed error = %v, want 1 and nil", hookCalls, hookErr)
		}
		if hookedNotices != 1 || hookedDelayed != 1 || hookedShelved != 0 {
			t.Fatalf("Published observed notices=%d delayed=%d shelved=%d, want 1, 1, 0 after commit",
				hookedNotices, hookedDelayed, hookedShelved)
		}
		queries := fm.eventsQueries()
		if len(queries) != 1 || queries[0].after != 70 || queries[0].limit != 1 {
			t.Fatalf("SourceEvents calls = %+v, want one after 70 limit 1", queries)
		}
		notices := trainRetryNoticeRows(t, e.db)
		if len(notices) != 1 {
			t.Fatalf("notifications = %+v, want 1", notices)
		}
		row := notices[0]
		wantText := "Segment 31 on main failed checks\n" +
			"Unit: Unit 12 (example/app#41 New title)\n" +
			"Branch: " + trainHandleBranch + "\n" +
			"Head a1b2c3d"
		if row.Number != 1 || row.ProjectID != 2 || row.ItemID != 12 || row.Event != recipients.EventSegmentFailed {
			t.Errorf("notice identity = %+v, want number 1 project 2 item 12 event segment-failed", row)
		}
		if row.Text != wantText {
			t.Errorf("notice text = %q, want %q", row.Text, wantText)
		}
		if !row.At.Equal(eventAt.UTC()) {
			t.Errorf("notice at = %v, want original event time %v", row.At, eventAt.UTC())
		}
		if !row.CreatedAt.Equal(e.clock.Now().UTC()) {
			t.Errorf("notice created_at = %v, want %v", row.CreatedAt, e.clock.Now().UTC())
		}
		if got := processorRecipients(t, e.db, 1); !slices.Equal(got, []session.SessionID{50, 60}) {
			t.Errorf("recipients = %v, want [50 60] from current owner and assignee", got)
		}
		data := storedNotificationData(t, row.Data)
		if data.Train == nil || *data.Train != (storedTrainMetadata{Target: "main", EventID: 71, SegmentID: 31}) {
			t.Errorf("stored train metadata = %+v, want main/71/31", data.Train)
		}
		if !data.Delayed {
			t.Errorf("stored data = %s, want delayed true", row.Data)
		}
		if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
			t.Fatalf("shelved rows after retry = %+v, want none", rows)
		}
		e.requirePosition(t, streamTrain, 71)
	})

	t.Run("target event marks train and delayed without segment id", func(t *testing.T) {
		e := newProcessorEnv(t)
		eventAt := e.base.Add(-2 * time.Hour)
		e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		e.led.putOwners(2, 30, 10)
		e.led.putOpenAssignees(2, 20, 30)
		fm := &fakeTrainManager{}
		fm.putEvent(trainRetryTargetEvent(t, 72, "target_paused", eventAt, 30))
		seedProcessorShelved(t, e.db, ShelvedChange{
			Project:       2,
			Source:        streamTrain,
			Seq:           72,
			Attempts:      1,
			LastError:     "old failure",
			FirstFailedAt: e.base.Add(-time.Hour),
			LastFailedAt:  e.base.Add(-30 * time.Minute),
		})
		e.setPosition(t, streamTrain, 72)
		m := e.newTrainModule(fm)
		p := newProcessor(m, newHandler(m))
		if err := p.runShelvedRetries(t.Context()); err != nil {
			t.Fatalf("runShelvedRetries: %v", err)
		}
		notices := trainRetryNoticeRows(t, e.db)
		if len(notices) != 1 {
			t.Fatalf("notifications = %+v, want 1", notices)
		}
		row := notices[0]
		wantText := "Target main paused\nReason: maintenance\nRequested by: user-a"
		if row.Number != 1 || row.Event != recipients.EventTargetPaused || row.Text != wantText || row.ItemID != 0 {
			t.Errorf("notice = %+v, want number 1 target-paused text %q", row, wantText)
		}
		if got := processorRecipients(t, e.db, 1); !slices.Equal(got, []session.SessionID{10, 20}) {
			t.Errorf("recipients = %v, want [10 20]", got)
		}
		data := storedNotificationData(t, row.Data)
		if data.Train == nil || *data.Train != (storedTrainMetadata{Target: "main", EventID: 72}) {
			t.Errorf("stored train metadata = %+v, want main/72 without segment id", data.Train)
		}
		if !data.Delayed {
			t.Errorf("stored data = %s, want delayed true", row.Data)
		}
		if strings.Contains(row.Data, "segment_id") {
			t.Errorf("target event data = %s, want no segment_id", row.Data)
		}
		if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
			t.Fatalf("shelved rows after retry = %+v, want none", rows)
		}
		e.requirePosition(t, streamTrain, 72)
	})
}

// TestTrainShelvedRetryFailureIncrementsAttempts checks a failed train retry increments attempts without notifications or position change and recovers afterward.
func TestTrainShelvedRetryFailureIncrementsAttempts(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	eventAt := base.Add(-2 * time.Hour)
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	e.led.putOwners(2, 30, 10)
	e.led.putOpenAssignees(2, 20, 30)
	fm := &fakeTrainManager{}
	fm.putEvent(trainRetryTargetEvent(t, 71, "target_paused", eventAt, 0))
	firstFailedAt := base.Add(-2 * time.Hour)
	row := ShelvedChange{
		Project:       2,
		Source:        streamTrain,
		Seq:           71,
		Attempts:      2,
		LastError:     "old failure",
		FirstFailedAt: firstFailedAt,
		LastFailedAt:  base.Add(-time.Hour),
	}
	seedProcessorShelved(t, e.db, row)
	e.setPosition(t, streamTrain, 71)
	failure := errors.New("project lookup failed")
	e.ext.setGetErr(failure)
	m := e.newTrainModule(fm)
	logs := &lockedBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	p := newProcessor(m, newHandler(m))
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries: %v", err)
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 {
		t.Fatalf("shelved rows after failed retry = %+v, want 1", rows)
	}
	got := rows[0]
	if got.Source != streamTrain || got.Seq != 71 || got.Attempts != 3 || got.LastError != failure.Error() {
		t.Errorf("shelved row = %+v, want train/71 attempts 3 last_error %q", got, failure.Error())
	}
	if !got.FirstFailedAt.Equal(firstFailedAt) || !got.LastFailedAt.Equal(base) {
		t.Errorf("shelved times = %v, %v, want first %v last %v", got.FirstFailedAt, got.LastFailedAt, firstFailedAt, base)
	}
	if notices := trainRetryNoticeRows(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications after failed retry = %+v, want none", notices)
	}
	e.requirePosition(t, streamTrain, 71)
	requireNoShelvedOrRestoredLogs(t, logs.String())

	e.ext.setGetErr(nil)
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries after recovery: %v", err)
	}
	notices := trainRetryNoticeRows(t, e.db)
	if len(notices) != 1 || !strings.HasPrefix(notices[0].Text, "Target main paused") {
		t.Fatalf("notifications after recovery = %+v, want one target-paused", notices)
	}
	data := storedNotificationData(t, notices[0].Data)
	if !data.Delayed || data.Train == nil || data.Train.EventID != 71 {
		t.Errorf("recovered notification data = %s, want delayed train metadata event 71", notices[0].Data)
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after recovery = %+v, want none", rows)
	}
	e.requirePosition(t, streamTrain, 71)
}

// TestTrainShelvedMissingEventFailsUntilSevenDayDrop checks a missing train event keeps failing until it is dropped after seven days.
func TestTrainShelvedMissingEventFailsUntilSevenDayDrop(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	fm := &fakeTrainManager{}
	firstFailedAt := base.Add(-time.Hour)
	seedProcessorShelved(t, e.db, ShelvedChange{
		Project:       2,
		Source:        streamTrain,
		Seq:           99,
		Attempts:      1,
		LastError:     "old failure",
		FirstFailedAt: firstFailedAt,
		LastFailedAt:  base.Add(-30 * time.Minute),
	})
	e.setPosition(t, streamTrain, 99)
	m := e.newTrainModule(fm)
	logs := &lockedBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	p := newProcessor(m, newHandler(m))
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries: %v", err)
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 {
		t.Fatalf("shelved rows after missing event retry = %+v, want 1", rows)
	}
	if rows[0].Attempts != 2 || !strings.Contains(rows[0].LastError, "train event 99 not found") {
		t.Errorf("shelved row = %+v, want attempts 2 missing event error", rows[0])
	}
	if !rows[0].FirstFailedAt.Equal(firstFailedAt) || !rows[0].LastFailedAt.Equal(base) {
		t.Errorf("shelved times = %v, %v, want first %v last %v", rows[0].FirstFailedAt, rows[0].LastFailedAt, firstFailedAt, base)
	}
	if notices := trainRetryNoticeRows(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications after missing event retry = %+v, want none", notices)
	}
	e.requirePosition(t, streamTrain, 99)

	e.clock.Advance(7*24*time.Hour - time.Hour - time.Nanosecond)
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries before expiry: %v", err)
	}
	rows = processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0].Attempts != 3 || rows[0].FirstFailedAt != firstFailedAt {
		t.Fatalf("shelved row before expiry = %+v, want attempts 3 first %v", rows, firstFailedAt)
	}
	if logged := logs.String(); strings.Contains(logged, "dropped shelved change") {
		t.Fatalf("logs before expiry = %q, want no drop", logged)
	}

	e.clock.Advance(time.Nanosecond)
	if err := p.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("runShelvedRetries at expiry: %v", err)
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows at expiry = %+v, want none", rows)
	}
	if notices := trainRetryNoticeRows(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications at expiry = %+v, want none", notices)
	}
	e.requirePosition(t, streamTrain, 99)
	logged := logs.String()
	for _, want := range []string{
		`msg="notify: dropped shelved change after 7 days"`,
		"stream=train", "seq=99", "project=2", "train event 99 not found",
	} {
		if !strings.Contains(logged, want) {
			t.Errorf("drop log = %q, want it to contain %q", logged, want)
		}
	}
	if got := strings.Count(logged, "dropped shelved change"); got != 1 {
		t.Errorf("drop log entries = %d, want 1: %q", got, logged)
	}
	requireNoShelvedOrRestoredLogs(t, logged)
	queries := fm.eventsQueries()
	if len(queries) != 3 {
		t.Fatalf("SourceEvents calls = %d, want 3", len(queries))
	}
	for i, q := range queries {
		if q.after != 98 || q.limit != 1 {
			t.Errorf("SourceEvents call %d args = after %d limit %d, want after 98 limit 1", i, q.after, q.limit)
		}
	}
}

// TestTrainDisabledShelvedSkipsAndExpires checks disabled train skips shelved retries on startup and hourly rounds, then drops expired rows with an error log.
func TestTrainDisabledShelvedSkipsAndExpires(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	firstFailedAt := base.Add(-time.Hour)
	row := ShelvedChange{
		Project:       2,
		Source:        streamTrain,
		Seq:           4,
		Attempts:      3,
		LastError:     "old train failure",
		FirstFailedAt: firstFailedAt,
		LastFailedAt:  base.Add(-30 * time.Minute),
	}
	seedProcessorShelved(t, e.db, row)
	e.setPosition(t, streamTrain, 4)

	m := e.newModule(e.clock)
	logs := &lockedBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	p := newProcessor(m, newHandler(m))
	if _, ok := p.sources[streamTrain]; ok {
		t.Fatal("train shelved source registered while train is disabled")
	}
	m.background = []background{p}
	m.Start(t.Context())
	t.Cleanup(m.Stop)

	waitProcessorFor(t, "startup retry round with disabled train", func() bool {
		return m.Idle() && e.clock.WaitersAt(base.Add(time.Hour)) == 1
	})
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0] != row {
		t.Fatalf("shelved rows after startup retry = %+v, want unchanged %+v", rows, row)
	}
	if notices := trainRetryNoticeRows(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications after startup retry = %+v, want none", notices)
	}
	e.requirePosition(t, streamTrain, 4)
	if logged := logs.String(); logged != "" {
		t.Fatalf("logs after startup retry = %q, want none", logged)
	}

	e.clock.Advance(time.Hour)
	waitProcessorFor(t, "hourly retry round with disabled train", func() bool {
		return m.Idle() && e.clock.WaitersAt(base.Add(2*time.Hour)) == 1
	})
	rows = processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0] != row {
		t.Fatalf("shelved rows after hourly retry = %+v, want unchanged %+v", rows, row)
	}
	if notices := trainRetryNoticeRows(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications after hourly retry = %+v, want none", notices)
	}
	e.requirePosition(t, streamTrain, 4)
	if logged := logs.String(); logged != "" {
		t.Fatalf("logs after hourly retry = %q, want none", logged)
	}

	e.clock.Advance(7*24*time.Hour - 2*time.Hour)
	waitProcessorFor(t, "disabled train shelved row expiry", func() bool {
		return len(processorShelvedRows(t, e.db)) == 0 && m.Idle()
	})
	if notices := trainRetryNoticeRows(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications after expiry = %+v, want none", notices)
	}
	e.requirePosition(t, streamTrain, 4)
	logged := logs.String()
	for _, want := range []string{
		`msg="notify: dropped shelved change after 7 days"`,
		"stream=train", "seq=4", "project=2", "old train failure",
	} {
		if !strings.Contains(logged, want) {
			t.Errorf("drop log = %q, want it to contain %q", logged, want)
		}
	}
	if got := strings.Count(logged, "dropped shelved change"); got != 1 {
		t.Errorf("drop log entries = %d, want 1: %q", got, logged)
	}
	requireNoShelvedOrRestoredLogs(t, logged)
}

// TestTrainDisabledReenableRetriesShelved checks a shelved train row is untouched while disabled and retried with delayed metadata once train is re-enabled.
func TestTrainDisabledReenableRetriesShelved(t *testing.T) {
	t.Parallel()
	e := newProcessorEnv(t)
	base := e.base
	eventAt := base.Add(-2 * time.Hour)
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	e.led.putOwners(2, 30, 10)
	e.led.putOpenAssignees(2, 20, 30)
	fm := &fakeTrainManager{}
	fm.putEvent(trainRetryTargetEvent(t, 71, "target_paused", eventAt, 30))
	row := ShelvedChange{
		Project:       2,
		Source:        streamTrain,
		Seq:           71,
		Attempts:      2,
		LastError:     "old failure",
		FirstFailedAt: base.Add(-time.Hour),
		LastFailedAt:  base.Add(-30 * time.Minute),
	}
	seedProcessorShelved(t, e.db, row)
	e.setPosition(t, streamTrain, 71)

	disabled := e.newModule(e.clock)
	disabledProcessor := newProcessor(disabled, newHandler(disabled))
	if _, ok := disabledProcessor.sources[streamTrain]; ok {
		t.Fatal("train shelved source registered while train is disabled")
	}
	if err := disabledProcessor.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("disabled runShelvedRetries: %v", err)
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0] != row {
		t.Fatalf("shelved rows while disabled = %+v, want unchanged %+v", rows, row)
	}
	if queries := fm.eventsQueries(); len(queries) != 0 {
		t.Fatalf("SourceEvents calls while disabled = %+v, want none", queries)
	}
	if notices := trainRetryNoticeRows(t, e.db); len(notices) != 0 {
		t.Fatalf("notifications while disabled = %+v, want none", notices)
	}
	e.requirePosition(t, streamTrain, 71)

	enabled := e.newTrainModule(fm)
	enabledProcessor := newProcessor(enabled, newHandler(enabled))
	if err := enabledProcessor.runShelvedRetries(t.Context()); err != nil {
		t.Fatalf("enabled runShelvedRetries: %v", err)
	}
	queries := fm.eventsQueries()
	if len(queries) != 1 || queries[0].after != 70 || queries[0].limit != 1 {
		t.Fatalf("SourceEvents calls after re-enable = %+v, want one after 70 limit 1", queries)
	}
	notices := trainRetryNoticeRows(t, e.db)
	if len(notices) != 1 {
		t.Fatalf("notifications after re-enable = %+v, want 1", notices)
	}
	notice := notices[0]
	wantText := "Target main paused\nReason: maintenance\nRequested by: user-a"
	if notice.Number != 1 || notice.ProjectID != 2 || notice.ItemID != 0 ||
		notice.Event != recipients.EventTargetPaused || notice.Text != wantText {
		t.Errorf("retried notification = %+v, want number 1 target-paused text %q", notice, wantText)
	}
	if !notice.At.Equal(eventAt.UTC()) || !notice.CreatedAt.Equal(e.clock.Now().UTC()) {
		t.Errorf("retried times = at %v created_at %v, want %v and %v",
			notice.At, notice.CreatedAt, eventAt.UTC(), e.clock.Now().UTC())
	}
	if got := processorRecipients(t, e.db, 1); !slices.Equal(got, []session.SessionID{10, 20}) {
		t.Errorf("retried recipients = %v, want [10 20]", got)
	}
	data := storedNotificationData(t, notice.Data)
	if data.Train == nil || *data.Train != (storedTrainMetadata{Target: "main", EventID: 71}) {
		t.Errorf("retried train metadata = %+v, want main/71", data.Train)
	}
	if !data.Delayed {
		t.Errorf("retried data = %s, want delayed true", notice.Data)
	}
	if strings.Contains(notice.Data, "segment_id") {
		t.Errorf("target retried data = %s, want no segment_id", notice.Data)
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after re-enable retry = %+v, want none", rows)
	}
	e.requirePosition(t, streamTrain, 71)
}

func trainRetryNoticeRows(t *testing.T, db *gorm.DB) []trainRetryNoticeRow {
	t.Helper()
	var rows []trainRetryNoticeRow
	if err := db.Raw(
		"SELECT number, project_id, item_id, event, text, data, at, created_at FROM notifications ORDER BY number",
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	return rows
}

// TestTrainShelvedRetryRollsBackOnWriteFaults checks train retry write faults roll back and only the final commit publishes notifications.
func TestTrainShelvedRetryRollsBackOnWriteFaults(t *testing.T) {
	fault := dbtest.NewWriteFault()
	e := newProcessorEnv(t, core.Module{
		Name:      "test-notify-train-retry-fault",
		Resources: []any{fault.Plugin()},
	})
	base := e.base
	eventAt := base.Add(-2 * time.Hour)
	e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := trainHandleUnit(12, 41, "First unit", 30, 40)
	e.led.putItem(item)
	e.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, item.ID)
	fm := &fakeTrainManager{}
	fm.putEvent(trainRetrySegmentEvent(t, 71, "segment_failed", 31, eventAt, trainHandleBranch, trainHandleHead, 50, 0))
	row := ShelvedChange{
		Project:       2,
		Source:        streamTrain,
		Seq:           71,
		Attempts:      1,
		LastError:     "old failure",
		FirstFailedAt: base.Add(-time.Hour),
		LastFailedAt:  base.Add(-30 * time.Minute),
	}
	seedProcessorShelved(t, e.db, row)
	e.setPosition(t, streamTrain, 71)
	m := e.newTrainModule(fm)
	p := newProcessor(m, newHandler(m))
	source := p.sources[streamTrain]
	var hookCalls int
	observePublished(t, func() { hookCalls++ })
	dbtest.FailEachWrite(t, e.db, fault, func() error {
		return p.retryApplyShelved(t.Context(), row, source)
	})
	if hookCalls != 1 {
		t.Fatalf("Published calls across write faults = %d, want 1", hookCalls)
	}
	notices := trainRetryNoticeRows(t, e.db)
	if len(notices) != 1 {
		t.Fatalf("notifications after write faults = %+v, want 1", notices)
	}
	data := storedNotificationData(t, notices[0].Data)
	if !data.Delayed || data.Train == nil || *data.Train != (storedTrainMetadata{Target: "main", EventID: 71, SegmentID: 31}) {
		t.Errorf("notification data = %s, want delayed train main/71/31", notices[0].Data)
	}
	if rows := processorShelvedRows(t, e.db); len(rows) != 0 {
		t.Fatalf("shelved rows after successful retry = %+v, want none", rows)
	}
	e.requirePosition(t, streamTrain, 71)
}
