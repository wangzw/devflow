package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	landingCheckSHA1 = "1111111111111111111111111111111111111111"
	landingCheckSHA2 = "2222222222222222222222222222222222222222"
	landingCheckSHA3 = "3333333333333333333333333333333333333333"
	landingCheckBase = "0000000000000000000000000000000000000000"
)

type landingCheckRig struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
}

func landingCheckNewRig(t *testing.T) *landingCheckRig {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		return external.Commit{SHA: sha}, external.CommitExists, nil
	}
	f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		return true, nil
	}
	return &landingCheckRig{t: t, f: f, project: project}
}

func (r *landingCheckRig) session(name string) session.SessionID {
	return r.f.sessions.add(name, r.project)
}

func (r *landingCheckRig) unit(title string) ItemID {
	return r.unitIn(r.project, title)
}

func (r *landingCheckRig) unitIn(project external.ProjectID, title string) ItemID {
	r.t.Helper()
	row := itemRow{ProjectID: project, Kind: KindUnit, Title: title}
	if err := r.f.db.Create(&row).Error; err != nil {
		r.t.Fatalf("ledger test: creating unit %q: %v", title, err)
	}
	return row.ID
}

func (r *landingCheckRig) event(e newEvent) EventID {
	return r.eventAs("", e)
}

func (r *landingCheckRig) eventAs(as string, e newEvent) EventID {
	r.t.Helper()
	return r.f.event(r.t, as, e)
}

func (r *landingCheckRig) board(item ItemID, commit string) EventID {
	return r.event(newEvent{
		Item:   item,
		Event:  EventBoarded,
		Commit: commit,
		Base:   landingCheckBase,
		Branch: "segment/test",
	})
}

func (r *landingCheckRig) boardAs(as string, item ItemID, commit string) EventID {
	return r.eventAs(as, newEvent{
		Item:   item,
		Event:  EventBoarded,
		Commit: commit,
		Base:   landingCheckBase,
		Branch: "segment/test",
	})
}

func (r *landingCheckRig) dependency(waiter, on ItemID, until Event, blocks Step) {
	r.t.Helper()
	row := dependencyRow{ItemID: waiter, DependsOn: on, Until: until, Blocks: blocks, Reason: "test"}
	if err := r.f.db.Create(&row).Error; err != nil {
		r.t.Fatalf("ledger test: creating dependency: %v", err)
	}
}

func (r *landingCheckRig) eventsOf(item ItemID) []eventRow {
	r.t.Helper()
	var rows []eventRow
	if err := r.f.db.Where("item_id = ?", item).Order("position ASC").Find(&rows).Error; err != nil {
		r.t.Fatalf("ledger test: loading events of unit %d: %v", item, err)
	}
	return rows
}

func (r *landingCheckRig) landed(item ItemID) []eventRow {
	rows := r.eventsOf(item)
	var out []eventRow
	for _, row := range rows {
		if row.Event == EventLanded && row.DeletedAt == nil {
			out = append(out, row)
		}
	}
	return out
}

func (r *landingCheckRig) status(item ItemID) Event {
	r.t.Helper()
	var got Item
	err := dbtx.Read(r.t.Context(), r.f.db, func(tx *gorm.DB) error {
		var err error
		got, err = r.f.svc.Get(tx, item)
		return err
	})
	if err != nil {
		r.t.Fatalf("ledger test: loading unit %d: %v", item, err)
	}
	return got.Status
}

func (r *landingCheckRig) unitOf(commit string) (ItemID, bool) {
	r.t.Helper()
	var id ItemID
	var ok bool
	err := dbtx.Read(r.t.Context(), r.f.db, func(tx *gorm.DB) error {
		var err error
		id, ok, err = r.f.svc.UnitOf(tx, r.project, commit)
		return err
	})
	if err != nil {
		r.t.Fatalf("ledger test: UnitOf(%q): %v", commit, err)
	}
	return id, ok
}

func (r *landingCheckRig) metrics(item ItemID) []metricRow {
	r.t.Helper()
	var rows []metricRow
	if err := r.f.db.Where("item_id = ?", item).Order("at ASC, name ASC").Find(&rows).Error; err != nil {
		r.t.Fatalf("ledger test: loading metrics of unit %d: %v", item, err)
	}
	return rows
}

func (r *landingCheckRig) lastSeq() int64 {
	r.t.Helper()
	var seq int64
	err := dbtx.Read(r.t.Context(), r.f.db, func(tx *gorm.DB) error {
		var err error
		seq, err = r.f.svc.LastSeq(tx)
		return err
	})
	if err != nil {
		r.t.Fatalf("ledger test: loading last sequence: %v", err)
	}
	return seq
}

func (r *landingCheckRig) changes(after int64) []Change {
	r.t.Helper()
	var out []Change
	err := dbtx.Read(r.t.Context(), r.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = r.f.svc.Changes(tx, after, 0)
		return err
	})
	if err != nil {
		r.t.Fatalf("ledger test: loading changes: %v", err)
	}
	return out
}

func (r *landingCheckRig) deleteEvent(id EventID) {
	r.t.Helper()
	by := r.session("engineer-1")
	deletedAt := r.f.clock.Now()
	err := dbtx.Write(r.t.Context(), r.f.db, func(tx *gorm.DB) error {
		if err := tx.Model(&eventRow{}).Where("id = ?", id).Updates(map[string]any{
			"deleted_at":    deletedAt,
			"deleted_by":    by,
			"delete_reason": "test deletion",
		}).Error; err != nil {
			return err
		}
		return tx.Where("event_id = ?", id).Delete(&segmentCommitRow{}).Error
	})
	if err != nil {
		r.t.Fatalf("ledger test: deleting event %d: %v", id, err)
	}
}

type landingCheckRecord struct {
	level   slog.Level
	message string
	attrs   map[string]slog.Value
}

type landingCheckLog struct {
	mu      sync.Mutex
	records []landingCheckRecord
}

func (h *landingCheckLog) Enabled(context.Context, slog.Level) bool { return true }

func (h *landingCheckLog) Handle(_ context.Context, rec slog.Record) error {
	out := landingCheckRecord{level: rec.Level, message: rec.Message, attrs: map[string]slog.Value{}}
	rec.Attrs(func(a slog.Attr) bool {
		out.attrs[a.Key] = a.Value
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, out)
	h.mu.Unlock()
	return nil
}

func (h *landingCheckLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *landingCheckLog) WithGroup(string) slog.Handler      { return h }

func (h *landingCheckLog) snapshot() []landingCheckRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]landingCheckRecord, len(h.records))
	copy(out, h.records)
	return out
}

func landingCheckContext(ctx context.Context, h *landingCheckLog) context.Context {
	return speedlog.WithLogger(ctx, slog.New(h))
}

func landingCheckAttr(rec landingCheckRecord, key string) string {
	v, ok := rec.attrs[key]
	if !ok {
		return ""
	}
	return fmt.Sprint(v.Any())
}

func landingCheckCountQueries(t *testing.T, db *gorm.DB, fn func()) int {
	t.Helper()
	var count atomic.Int64
	const name = "ledger-test-landing-count-queries"
	inc := func(*gorm.DB) { count.Add(1) }
	queryCB := db.Callback().Query()
	if err := queryCB.After("gorm:query").Register(name, inc); err != nil {
		t.Fatalf("registering query counter: %v", err)
	}
	rowCB := db.Callback().Row()
	if err := rowCB.After("gorm:row").Register(name, inc); err != nil {
		t.Fatalf("registering row counter: %v", err)
	}
	defer func() {
		if err := queryCB.Remove(name); err != nil {
			t.Errorf("removing query counter: %v", err)
		}
		if err := rowCB.Remove(name); err != nil {
			t.Errorf("removing row counter: %v", err)
		}
	}()
	fn()
	return int(count.Load())
}

// TestLandingCheckRegistersLandedForBoarded checks REQ-ledger-033: a boarded unit on the target branch gets one service landing with duration and change.
func TestLandingCheckRegistersLandedForBoarded(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	r.session("engineer-1")
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.event(newEvent{Item: unit, Event: EventStarted})
	boarded := r.boardAs("engineer-1", unit, landingCheckSHA1)
	r.f.clock.Advance(2 * time.Minute)
	at := r.f.clock.Now()
	seq := r.lastSeq()

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}

	landed := r.landed(unit)
	if len(landed) != 1 {
		t.Fatalf("landed event count = %d, want 1", len(landed))
	}
	row := landed[0]
	if row.Event != EventLanded || row.Commit != landingCheckSHA1 || row.Base != "" || row.By != nil {
		t.Fatalf("landed event = {event:%s commit:%q base:%q by:%v}, want landed with full commit and no base or session", row.Event, row.Commit, row.Base, row.By)
	}
	if !row.At.Equal(at) {
		t.Fatalf("landed at = %v, want %v", row.At, at)
	}
	var boardedRow eventRow
	for _, ev := range r.eventsOf(unit) {
		if ev.ID == boarded {
			boardedRow = ev
			break
		}
	}
	if boardedRow.ID == 0 || row.Position != boardedRow.Position+1 {
		t.Fatalf("landed position = %d, boarded position = %d, want landed directly after boarded", row.Position, boardedRow.Position)
	}
	if got := r.status(unit); got != EventLanded {
		t.Fatalf("status = %s, want %s", got, EventLanded)
	}

	foundDuration := false
	for _, m := range r.metrics(unit) {
		if m.Name == "boarded..landed" {
			foundDuration = true
			if m.Value != 120 {
				t.Fatalf("boarded..landed = %v, want 120", m.Value)
			}
		}
	}
	if !foundDuration {
		t.Fatal("boarded..landed duration not written")
	}

	changes := r.changes(seq)
	if len(changes) != 1 {
		t.Fatalf("changes after landing = %d, want 1: %+v", len(changes), changes)
	}
	change := changes[0]
	if change.Kind != ChangeEvent || change.Item != unit || change.Ref != int64(row.ID) || change.By != 0 {
		t.Fatalf("landing change = %+v, want service event change for landed event %d", change, row.ID)
	}
	var data EventData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		t.Fatalf("decoding landing change data: %v", err)
	}
	if data.Event != EventLanded || data.Backfilled {
		t.Fatalf("landing change data = %+v, want landed not backfilled", data)
	}

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("second checkBoarded: %v", err)
	}
	if got := len(r.landed(unit)); got != 1 {
		t.Fatalf("landed event count after repeat = %d, want 1", got)
	}
	if got := r.f.external.callCount("ResolveCommit"); got != 0 {
		t.Fatalf("ResolveCommit calls after repeat = %d, want 0", got)
	}
	if got := r.f.external.callCount("OnTarget"); got != 1 {
		t.Fatalf("OnTarget calls after repeat = %d, want 1", got)
	}
}

// TestLandingCheckRegistersAfterStatusEvents checks status events after boarding do not prevent landing registration.
func TestLandingCheckRegistersAfterStatusEvents(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		next newEvent
	}{
		{"returned", newEvent{Event: EventReturned, Note: "rework"}},
		{"started", newEvent{Event: EventStarted}},
		{"withdrawn", newEvent{Event: EventWithdrawn, Note: "stop"}},
		{"completed", newEvent{Event: EventCompleted}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := landingCheckNewRig(t)
			unit := r.unit(tc.name)
			r.event(newEvent{Item: unit, Event: EventCreated})
			r.board(unit, landingCheckSHA1)
			next := tc.next
			next.Item = unit
			r.event(next)

			if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
				t.Fatalf("checkBoarded: %v", err)
			}
			landed := r.landed(unit)
			if len(landed) != 1 || landed[0].Commit != landingCheckSHA1 || landed[0].By != nil {
				t.Fatalf("landed events = %+v, want one service landed event with commit %s", landed, landingCheckSHA1)
			}
			if got := r.status(unit); got != EventLanded {
				t.Fatalf("status = %s, want %s", got, EventLanded)
			}
		})
	}
}

// TestLandingCheckSkipsUnboardedAndLanded checks units that left the train, already landed, never boarded, or deleted their boarding are skipped.
func TestLandingCheckSkipsUnboardedAndLanded(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)

	down := r.unit("down")
	r.event(newEvent{Item: down, Event: EventCreated})
	r.board(down, landingCheckSHA1)
	r.event(newEvent{Item: down, Event: EventUnboarded, Note: "left the train"})

	alreadyLanded := r.unit("already landed")
	r.event(newEvent{Item: alreadyLanded, Event: EventCreated})
	r.board(alreadyLanded, landingCheckSHA2)
	existing := r.event(newEvent{Item: alreadyLanded, Event: EventLanded, Commit: landingCheckSHA3, Base: landingCheckBase})

	neverBoarded := r.unit("never boarded")
	r.event(newEvent{Item: neverBoarded, Event: EventCreated})
	r.event(newEvent{Item: neverBoarded, Event: EventStarted})

	deletedBoard := r.unit("deleted board")
	r.event(newEvent{Item: deletedBoard, Event: EventCreated})
	deletedID := r.board(deletedBoard, landingCheckSHA1)
	r.deleteEvent(deletedID)

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	if got := len(r.landed(down)); got != 0 {
		t.Fatalf("down unit landed event count = %d, want 0", got)
	}
	landed := r.landed(alreadyLanded)
	if len(landed) != 1 || landed[0].ID != existing {
		t.Fatalf("already landed unit events = %+v, want only existing event %d", landed, existing)
	}
	if got := len(r.landed(neverBoarded)); got != 0 {
		t.Fatalf("never boarded unit landed event count = %d, want 0", got)
	}
	if got := len(r.landed(deletedBoard)); got != 0 {
		t.Fatalf("deleted board unit landed event count = %d, want 0", got)
	}
	if got := r.f.external.callCount("ResolveCommit"); got != 0 {
		t.Fatalf("ResolveCommit calls = %d, want 0", got)
	}
	if got := r.f.external.callCount("OnTarget"); got != 0 {
		t.Fatalf("OnTarget calls = %d, want 0", got)
	}
}

// TestLandingCheckUsesLatestBoardedAfterUnboard checks a unit unboarded and boarded again is checked and landed with its latest full commit only.
func TestLandingCheckUsesLatestBoardedAfterUnboard(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.board(unit, landingCheckSHA1)
	r.event(newEvent{Item: unit, Event: EventUnboarded, Note: "back off"})
	r.board(unit, landingCheckSHA2)

	var checked []string
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, commit string) (bool, error) {
		checked = append(checked, commit)
		return true, nil
	}

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	if got := r.f.external.callCount("ResolveCommit"); got != 0 {
		t.Fatalf("ResolveCommit calls = %d, want 0", got)
	}
	if len(checked) != 1 || checked[0] != landingCheckSHA2 {
		t.Fatalf("OnTarget commits = %v, want only %s", checked, landingCheckSHA2)
	}
	landed := r.landed(unit)
	if len(landed) != 1 || landed[0].Commit != landingCheckSHA2 {
		t.Fatalf("landed events = %+v, want one with commit %s", landed, landingCheckSHA2)
	}
}

// TestLandingCheckReLandsAfterReopen checks a reopened and reboarded unit records a second landing after the first.
func TestLandingCheckReLandsAfterReopen(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.board(unit, landingCheckSHA1)
	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("first checkBoarded: %v", err)
	}

	r.f.clock.Advance(time.Minute)
	r.event(newEvent{Item: unit, Event: EventReopened, Note: "again"})
	r.event(newEvent{Item: unit, Event: EventStarted})
	r.board(unit, landingCheckSHA2)
	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("second checkBoarded: %v", err)
	}

	landed := r.landed(unit)
	if len(landed) != 2 {
		t.Fatalf("landed event count = %d, want 2: %+v", len(landed), landed)
	}
	if landed[0].Commit != landingCheckSHA1 || landed[1].Commit != landingCheckSHA2 {
		t.Fatalf("landed commits = [%q, %q], want [%q, %q]", landed[0].Commit, landed[1].Commit, landingCheckSHA1, landingCheckSHA2)
	}
	if landed[0].Position >= landed[1].Position {
		t.Fatalf("landed positions = [%d, %d], want second after first", landed[0].Position, landed[1].Position)
	}
}

// TestLandingCheckIgnoresDeletedUnboarded checks a deleted unboarded event does not end a boarding.
func TestLandingCheckIgnoresDeletedUnboarded(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.board(unit, landingCheckSHA1)
	unboarded := r.event(newEvent{Item: unit, Event: EventUnboarded, Note: "deleted later"})
	r.deleteEvent(unboarded)

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	landed := r.landed(unit)
	if len(landed) != 1 || landed[0].Commit != landingCheckSHA1 || landed[0].By != nil {
		t.Fatalf("landed events = %+v, want one service landed event with commit %s", landed, landingCheckSHA1)
	}
}

// TestLandingCheckReRegistersDeletedSessionLanding checks a deleted session landing is replaced by a service landing of the boarded commit.
func TestLandingCheckReRegistersDeletedSessionLanding(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	r.session("engineer-1")
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.board(unit, landingCheckSHA1)
	wrong := r.eventAs("engineer-1", newEvent{
		Item:    unit,
		Event:   EventLanded,
		Commit:  landingCheckSHA2,
		Base:    landingCheckBase,
		Commits: []string{landingCheckSHA2, landingCheckSHA3},
	})
	r.deleteEvent(wrong)

	var segments int64
	if err := r.f.db.Model(&segmentCommitRow{}).Where("event_id = ?", wrong).Count(&segments).Error; err != nil {
		t.Fatalf("counting segment commits: %v", err)
	}
	if segments != 0 {
		t.Fatalf("segment commits after deletion = %d, want 0", segments)
	}
	if got := len(r.landed(unit)); got != 0 {
		t.Fatalf("non-deleted landed count after deletion = %d, want 0", got)
	}

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	landed := r.landed(unit)
	if len(landed) != 1 || landed[0].Commit != landingCheckSHA1 || landed[0].By != nil {
		t.Fatalf("landed events = %+v, want one service landed event with commit %s", landed, landingCheckSHA1)
	}

	foundDeleted := false
	for _, ev := range r.eventsOf(unit) {
		if ev.ID == wrong && ev.DeletedAt != nil && ev.DeletedBy != nil && ev.DeleteReason == "test deletion" {
			foundDeleted = true
		}
	}
	if !foundDeleted {
		t.Fatalf("deleted session landing event %d not preserved with deletion fields", wrong)
	}
}

// TestLandingCheckOnTargetErrorThenSuccess checks an OnTarget error leaves the unit for the next run with one warning naming the project and reason.
func TestLandingCheckOnTargetErrorThenSuccess(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	r.f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		return external.Project{ID: id, Name: "example/app"}, nil
	}
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.board(unit, landingCheckSHA1)

	targetErr := errors.New("target head unavailable")
	calls := 0
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		calls++
		if calls == 1 {
			return false, targetErr
		}
		return true, nil
	}
	h := &landingCheckLog{}
	ctx := landingCheckContext(t.Context(), h)

	if err := r.f.svc.landing.checkBoarded(ctx); err != nil {
		t.Fatalf("checkBoarded with OnTarget error: %v", err)
	}
	if got := len(r.landed(unit)); got != 0 {
		t.Fatalf("landed event count after OnTarget error = %d, want 0", got)
	}
	records := h.snapshot()
	if len(records) != 1 {
		t.Fatalf("log records after OnTarget error = %d, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.level != slog.LevelWarn {
		t.Fatalf("log level = %v, want Warn", rec.level)
	}
	if got := landingCheckAttr(rec, "project"); got != "example/app" {
		t.Fatalf("log project = %q, want example/app", got)
	}
	if got := landingCheckAttr(rec, "error"); !strings.Contains(got, targetErr.Error()) {
		t.Fatalf("log error = %q, want it to contain %q", got, targetErr.Error())
	}

	if err := r.f.svc.landing.checkBoarded(ctx); err != nil {
		t.Fatalf("second checkBoarded: %v", err)
	}
	landed := r.landed(unit)
	if len(landed) != 1 || landed[0].Commit != landingCheckSHA1 || landed[0].By != nil {
		t.Fatalf("landed events = %+v, want one service landed event with commit %s", landed, landingCheckSHA1)
	}
	if got := len(h.snapshot()); got != 1 {
		t.Fatalf("log records after success = %d, want 1", got)
	}
}

// TestLandingCheckNotOnTargetLeavesWithoutWarning checks a full commit not on the target branch is not resolved, warned about, or landed.
func TestLandingCheckNotOnTargetLeavesWithoutWarning(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.board(unit, landingCheckSHA1)

	calls := 0
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		calls++
		return false, nil
	}
	h := &landingCheckLog{}
	ctx := landingCheckContext(t.Context(), h)

	if err := r.f.svc.landing.checkBoarded(ctx); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	if got := len(r.landed(unit)); got != 0 {
		t.Fatalf("landed event count = %d, want 0", got)
	}
	if calls != 1 {
		t.Fatalf("OnTarget calls = %d, want 1", calls)
	}
	if got := r.f.external.callCount("ResolveCommit"); got != 0 {
		t.Fatalf("ResolveCommit calls = %d, want 0", got)
	}
	if got := len(h.snapshot()); got != 0 {
		t.Fatalf("log records = %d, want 0: %+v", got, h.snapshot())
	}
}

// TestLandingCheckResolveFailureLeavesForNextRun checks abbreviated commits that cannot be resolved wait for the next run with a warning.
func TestLandingCheckResolveFailureLeavesForNextRun(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		fail   func(context.Context, external.ProjectID, string) (external.Commit, external.CommitState, error)
		reason string
	}{
		{
			"missing",
			func(context.Context, external.ProjectID, string) (external.Commit, external.CommitState, error) {
				return external.Commit{}, external.CommitMissing, nil
			},
			"missing",
		},
		{
			"unknown",
			func(context.Context, external.ProjectID, string) (external.Commit, external.CommitState, error) {
				return external.Commit{SHA: "abcdef1"}, external.CommitUnknown, nil
			},
			"unknown",
		},
		{
			"error",
			func(context.Context, external.ProjectID, string) (external.Commit, external.CommitState, error) {
				return external.Commit{}, "", errors.New("git failed")
			},
			"git failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := landingCheckNewRig(t)
			unit := r.unit("unit")
			r.event(newEvent{Item: unit, Event: EventCreated})
			r.board(unit, "abcdef1")

			resolveCalls := 0
			r.f.external.ResolveCommitFn = func(ctx context.Context, id external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
				resolveCalls++
				if resolveCalls == 1 {
					return tc.fail(ctx, id, sha)
				}
				return external.Commit{SHA: landingCheckSHA1}, external.CommitExists, nil
			}
			targetCalls := 0
			r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, commit string) (bool, error) {
				targetCalls++
				if commit != landingCheckSHA1 {
					t.Errorf("OnTarget commit = %q, want full %q", commit, landingCheckSHA1)
				}
				return true, nil
			}
			h := &landingCheckLog{}
			ctx := landingCheckContext(t.Context(), h)

			if err := r.f.svc.landing.checkBoarded(ctx); err != nil {
				t.Fatalf("checkBoarded with resolve failure: %v", err)
			}
			if got := len(r.landed(unit)); got != 0 {
				t.Fatalf("landed event count after resolve failure = %d, want 0", got)
			}
			if targetCalls != 0 {
				t.Fatalf("OnTarget calls after resolve failure = %d, want 0", targetCalls)
			}
			records := h.snapshot()
			if len(records) != 1 || records[0].level != slog.LevelWarn {
				t.Fatalf("log records after resolve failure = %+v, want one Warn", records)
			}
			if got := landingCheckAttr(records[0], "error"); !strings.Contains(got, tc.reason) {
				t.Fatalf("log error = %q, want it to contain %q", got, tc.reason)
			}

			if err := r.f.svc.landing.checkBoarded(ctx); err != nil {
				t.Fatalf("second checkBoarded: %v", err)
			}
			landed := r.landed(unit)
			if len(landed) != 1 || landed[0].Commit != landingCheckSHA1 || landed[0].By != nil {
				t.Fatalf("landed events = %+v, want one service landed event with commit %s", landed, landingCheckSHA1)
			}
			for _, ev := range r.eventsOf(unit) {
				if ev.Event == EventBoarded && ev.Commit != "abcdef1" {
					t.Fatalf("boarded commit = %q, want original abbreviated commit unchanged", ev.Commit)
				}
			}
			if targetCalls != 1 {
				t.Fatalf("OnTarget calls after success = %d, want 1", targetCalls)
			}
			if got := len(h.snapshot()); got != 1 {
				t.Fatalf("log records after success = %d, want 1", got)
			}
		})
	}
}

// TestLandingCheckRechecksBeforeWrite checks an unboarding recorded after OnTarget prevents the landing and leaves the database unchanged.
func TestLandingCheckRechecksBeforeWrite(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.board(unit, landingCheckSHA1)

	var dumpAfterHook string
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		r.event(newEvent{Item: unit, Event: EventUnboarded, Note: "left after OnTarget"})
		dumpAfterHook = dbtest.Dump(t, r.f.db)
		return true, nil
	}

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	if got := len(r.landed(unit)); got != 0 {
		t.Fatalf("landed event count = %d, want 0", got)
	}
	if after := dbtest.Dump(t, r.f.db); after != dumpAfterHook {
		t.Fatalf("database changed after failed in-transaction recheck:\nbefore:\n%s\nafter:\n%s", dumpAfterHook, after)
	}
}

// TestLandingCheckWarnsOncePerProject checks OnTarget errors write one warning per project per run.
func TestLandingCheckWarnsOncePerProject(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	other := r.f.external.addProject("example/other")
	names := map[external.ProjectID]string{
		r.project: "example/app",
		other:     "example/other",
	}
	r.f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		return external.Project{ID: id, Name: names[id]}, nil
	}
	units := []ItemID{
		r.unitIn(r.project, "a1"),
		r.unitIn(r.project, "a2"),
		r.unitIn(other, "b1"),
	}
	for _, unit := range units {
		r.event(newEvent{Item: unit, Event: EventCreated})
		r.board(unit, landingCheckSHA1)
	}
	targetErr := errors.New("target head not read")
	targetCalls := 0
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
		targetCalls++
		return false, targetErr
	}
	h := &landingCheckLog{}
	ctx := landingCheckContext(t.Context(), h)

	if err := r.f.svc.landing.checkBoarded(ctx); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	if targetCalls != 3 {
		t.Fatalf("OnTarget calls = %d, want 3", targetCalls)
	}
	for _, unit := range units {
		if got := len(r.landed(unit)); got != 0 {
			t.Fatalf("unit %d landed event count = %d, want 0", unit, got)
		}
	}
	records := h.snapshot()
	if len(records) != 2 {
		t.Fatalf("log records = %d, want 2 (one per project): %+v", len(records), records)
	}
	seen := make(map[string]int)
	for _, rec := range records {
		if rec.level != slog.LevelWarn {
			t.Fatalf("log level = %v, want Warn", rec.level)
		}
		project := landingCheckAttr(rec, "project")
		seen[project]++
		if got := landingCheckAttr(rec, "error"); !strings.Contains(got, targetErr.Error()) {
			t.Fatalf("log error = %q, want it to contain %q", got, targetErr.Error())
		}
	}
	if seen["example/app"] != 1 || seen["example/other"] != 1 {
		t.Fatalf("warnings per project = %v, want one each for example/app and example/other", seen)
	}
}

// TestLandingCheckDependencyMet checks a service landing records dependency-met for a unit waiting to board.
func TestLandingCheckDependencyMet(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	waitee := r.unit("waitee")
	waiter := r.unit("waiter")
	r.event(newEvent{Item: waitee, Event: EventCreated})
	r.event(newEvent{Item: waiter, Event: EventCreated})
	r.dependency(waiter, waitee, EventLanded, StepBoard)
	r.board(waitee, landingCheckSHA1)
	seq := r.lastSeq()

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	landed := r.landed(waitee)
	if len(landed) != 1 || landed[0].Commit != landingCheckSHA1 {
		t.Fatalf("landed events = %+v, want one with commit %s", landed, landingCheckSHA1)
	}
	var met []Change
	for _, change := range r.changes(seq) {
		if change.Kind == ChangeDependencyMet {
			met = append(met, change)
		}
	}
	if len(met) != 1 {
		t.Fatalf("dependency-met changes = %d, want 1", len(met))
	}
	change := met[0]
	if change.Item != waiter || change.Project != r.project || change.By != 0 {
		t.Fatalf("dependency-met change = %+v, want waiter %d in project %d with By zero", change, waiter, r.project)
	}
	var data DependencyData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		t.Fatalf("decoding dependency-met data: %v", err)
	}
	if data.Step != StepBoard || data.CausedByItem != waitee || data.CausedByEvent != EventLanded || data.Deleted {
		t.Fatalf("dependency-met data = %+v, want board met by landed on unit %d", data, waitee)
	}
}

// TestLandingCheckFailEachWrite checks each failed write leaves the database unchanged and the first complete run records the landing once.
func TestLandingCheckFailEachWrite(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.board(unit, landingCheckSHA1)

	do := func() error {
		return r.f.svc.landing.checkBoarded(t.Context())
	}
	dbtest.FailEachWrite(t, r.f.db, r.f.fault, do)

	landed := r.landed(unit)
	if len(landed) != 1 || landed[0].Commit != landingCheckSHA1 || landed[0].By != nil {
		t.Fatalf("landed events = %+v, want one service landed event with commit %s", landed, landingCheckSHA1)
	}
	if got := r.status(unit); got != EventLanded {
		t.Fatalf("status = %s, want %s", got, EventLanded)
	}
}

// TestLandingCheckSkipsWhenBoardedAgainBeforeWrite checks a boarding recorded after OnTarget prevents the old landing and the new boarding lands on the next run.
func TestLandingCheckSkipsWhenBoardedAgainBeforeWrite(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	r.board(unit, landingCheckSHA1)

	calls := 0
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, commit string) (bool, error) {
		calls++
		switch calls {
		case 1:
			if commit != landingCheckSHA1 {
				t.Errorf("first OnTarget commit = %q, want %q", commit, landingCheckSHA1)
			}
			r.board(unit, landingCheckSHA2)
		case 2:
			if commit != landingCheckSHA2 {
				t.Errorf("second OnTarget commit = %q, want %q", commit, landingCheckSHA2)
			}
		default:
			t.Errorf("unexpected OnTarget call %d with commit %q", calls, commit)
		}
		return true, nil
	}

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("first checkBoarded: %v", err)
	}
	if got := len(r.landed(unit)); got != 0 {
		t.Fatalf("landed event count after reboarding = %d, want 0", got)
	}

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("second checkBoarded: %v", err)
	}
	if calls != 2 {
		t.Fatalf("OnTarget calls = %d, want 2", calls)
	}
	landed := r.landed(unit)
	if len(landed) != 1 || landed[0].Commit != landingCheckSHA2 || landed[0].By != nil {
		t.Fatalf("landed events = %+v, want one service landing with commit %s", landed, landingCheckSHA2)
	}
}

// TestLandingCheckLandsSeveralUnitsInBoardingOrder checks several units sharing a tip land in boarding order and the earliest owner gets the commit.
func TestLandingCheckLandsSeveralUnitsInBoardingOrder(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	low := r.unit("low")
	high := r.unit("high")
	if low >= high {
		t.Fatalf("item ids = %d, %d, want low < high", low, high)
	}
	highBoarded := r.board(high, landingCheckSHA1)
	lowBoarded := r.board(low, landingCheckSHA1)
	if highBoarded >= lowBoarded {
		t.Fatalf("boarded event ids = %d, %d, want high boarded first", highBoarded, lowBoarded)
	}

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	highLanded := r.landed(high)
	lowLanded := r.landed(low)
	if len(highLanded) != 1 || highLanded[0].Commit != landingCheckSHA1 || highLanded[0].By != nil {
		t.Fatalf("high unit landed events = %+v, want one service landing with commit %s", highLanded, landingCheckSHA1)
	}
	if len(lowLanded) != 1 || lowLanded[0].Commit != landingCheckSHA1 || lowLanded[0].By != nil {
		t.Fatalf("low unit landed events = %+v, want one service landing with commit %s", lowLanded, landingCheckSHA1)
	}
	if highLanded[0].ID >= lowLanded[0].ID {
		t.Fatalf("landed event ids = high %d, low %d, want high landed first", highLanded[0].ID, lowLanded[0].ID)
	}
	if got, ok := r.unitOf(landingCheckSHA1); !ok || got != high {
		t.Fatalf("UnitOf(%s) = %d, %v, want first-boarded unit %d", landingCheckSHA1, got, ok, high)
	}
}

// TestLandingCheckContinuesAfterOnTargetError checks an OnTarget error for one unit does not stop a later unit of the same project from landing in the same run.
func TestLandingCheckContinuesAfterOnTargetError(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	r.f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		return external.Project{ID: id, Name: "example/app"}, nil
	}
	first := r.unit("first")
	second := r.unit("second")
	r.board(first, landingCheckSHA1)
	r.board(second, landingCheckSHA2)
	targetErr := errors.New("target head unavailable")
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, commit string) (bool, error) {
		if commit == landingCheckSHA1 {
			return false, targetErr
		}
		return true, nil
	}
	h := &landingCheckLog{}
	ctx := landingCheckContext(t.Context(), h)

	if err := r.f.svc.landing.checkBoarded(ctx); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	if got := len(r.landed(first)); got != 0 {
		t.Fatalf("first unit landed event count = %d, want 0", got)
	}
	landed := r.landed(second)
	if len(landed) != 1 || landed[0].Commit != landingCheckSHA2 || landed[0].By != nil {
		t.Fatalf("second unit landed events = %+v, want one service landing with commit %s", landed, landingCheckSHA2)
	}
	records := h.snapshot()
	if len(records) != 1 || records[0].level != slog.LevelWarn {
		t.Fatalf("log records = %+v, want one Warn", records)
	}
	if got := landingCheckAttr(records[0], "project"); got != "example/app" {
		t.Fatalf("log project = %q, want example/app", got)
	}
	if got := landingCheckAttr(records[0], "error"); !strings.Contains(got, targetErr.Error()) {
		t.Fatalf("log error = %q, want it to contain %q", got, targetErr.Error())
	}
}

// TestLandingCheckLatestBoardedUsesPositionNotID checks a landing uses the boarded event with the latest ledger position when an earlier boarding was backfilled.
func TestLandingCheckLatestBoardedUsesPositionNotID(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	later := r.board(unit, landingCheckSHA2)
	backfilled := r.event(newEvent{
		Item:   unit,
		Event:  EventBoarded,
		Commit: landingCheckSHA1,
		Base:   landingCheckBase,
		Branch: "segment/test",
		Before: later,
	})
	if backfilled <= later {
		t.Fatalf("backfilled event id = %d, want greater than %d", backfilled, later)
	}
	var checked []string
	r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, commit string) (bool, error) {
		checked = append(checked, commit)
		return true, nil
	}

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	if len(checked) != 1 || checked[0] != landingCheckSHA2 {
		t.Fatalf("OnTarget commits = %v, want only %s", checked, landingCheckSHA2)
	}
	landed := r.landed(unit)
	if len(landed) != 1 || landed[0].Commit != landingCheckSHA2 || landed[0].By != nil {
		t.Fatalf("landed events = %+v, want one service landing with commit %s", landed, landingCheckSHA2)
	}
}

// TestLandingCheckBackfilledBoardedBeforeUnboarded checks a backfilled boarding followed by an unboarded event in ledger order ends that boarding without checking or landing it.
func TestLandingCheckBackfilledBoardedBeforeUnboarded(t *testing.T) {
	t.Parallel()
	r := landingCheckNewRig(t)
	unit := r.unit("unit")
	r.event(newEvent{Item: unit, Event: EventCreated})
	unboarded := r.event(newEvent{Item: unit, Event: EventUnboarded, Note: "left the train"})
	backfilled := r.event(newEvent{
		Item:   unit,
		Event:  EventBoarded,
		Commit: landingCheckSHA1,
		Base:   landingCheckBase,
		Branch: "segment/test",
		Before: unboarded,
	})
	if backfilled <= unboarded {
		t.Fatalf("backfilled event id = %d, want greater than %d", backfilled, unboarded)
	}

	if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
		t.Fatalf("checkBoarded: %v", err)
	}
	if got := r.f.external.callCount("OnTarget"); got != 0 {
		t.Fatalf("OnTarget calls = %d, want 0", got)
	}
	if got := len(r.landed(unit)); got != 0 {
		t.Fatalf("landed event count = %d, want 0", got)
	}
	var boardedPosition int
	for _, ev := range r.eventsOf(unit) {
		if ev.ID == backfilled {
			boardedPosition = ev.Position
		}
	}
	var ended bool
	if err := dbtx.Read(t.Context(), r.f.db, func(tx *gorm.DB) error {
		var err error
		ended, err = boardingEndedAfterIn(tx, unit, boardedPosition)
		return err
	}); err != nil {
		t.Fatalf("boardingEndedAfterIn: %v", err)
	}
	if !ended {
		t.Fatal("boardingEndedAfterIn = false, want the unboarded event after the backfilled boarding to end it")
	}
}

// TestLandingCheckChecksFullCommitLengthsWithoutResolving checks full 40 and 64 character commit IDs go straight to OnTarget without ResolveCommit.
func TestLandingCheckChecksFullCommitLengthsWithoutResolving(t *testing.T) {
	t.Parallel()
	for _, commit := range []string{landingCheckSHA1, strings.Repeat("a", 64)} {
		r := landingCheckNewRig(t)
		unit := r.unit("unit")
		r.event(newEvent{Item: unit, Event: EventCreated})
		r.board(unit, commit)
		var checked []string
		r.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, got string) (bool, error) {
			checked = append(checked, got)
			return true, nil
		}
		if err := r.f.svc.landing.checkBoarded(t.Context()); err != nil {
			t.Fatalf("checkBoarded for %d-character commit: %v", len(commit), err)
		}
		if got := r.f.external.callCount("ResolveCommit"); got != 0 {
			t.Fatalf("ResolveCommit calls for %d-character commit = %d, want 0", len(commit), got)
		}
		if len(checked) != 1 || checked[0] != commit {
			t.Fatalf("OnTarget commits for %d-character commit = %v, want [%s]", len(commit), checked, commit)
		}
		landed := r.landed(unit)
		if len(landed) != 1 || landed[0].Commit != commit || landed[0].By != nil {
			t.Fatalf("landed events for %d-character commit = %+v, want one service landing with commit %s", len(commit), landed, commit)
		}
	}
}

// TestLandingCheckCandidateQueriesIndependentOfLandedUnits checks finding landing candidates uses the same number of queries regardless of landed units.
func TestLandingCheckCandidateQueriesIndependentOfLandedUnits(t *testing.T) {
	t.Parallel()
	measure := func(landedCount int) int {
		r := landingCheckNewRig(t)
		active := r.unit("active")
		r.board(active, landingCheckSHA1)
		for i := 0; i < landedCount; i++ {
			unit := r.unit(fmt.Sprintf("landed-%d", i))
			r.board(unit, landingCheckSHA1)
			r.event(newEvent{Item: unit, Event: EventLanded, Commit: landingCheckSHA1, Base: landingCheckBase})
		}
		return landingCheckCountQueries(t, r.f.db, func() {
			candidates, err := r.f.svc.landing.boardedCandidates(t.Context())
			if err != nil {
				t.Fatalf("boardedCandidates: %v", err)
			}
			if len(candidates) != 1 || candidates[0].item != active {
				t.Fatalf("candidates = %+v, want only unit %d", candidates, active)
			}
		})
	}
	one := measure(1)
	fifty := measure(50)
	if one != fifty {
		t.Fatalf("candidate queries with 1 landed unit = %d, with 50 = %d, want equal", one, fifty)
	}
	if one == 0 {
		t.Fatal("boardedCandidates issued no queries")
	}
}
