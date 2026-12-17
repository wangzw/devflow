package ledger

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	segTip1    = "1111111111111111111111111111111111111111"
	segTip2    = "2222222222222222222222222222222222222222"
	segCommitA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	segCommitB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	segCommitC = "cccccccccccccccccccccccccccccccccccccccc"
	segCommitD = "dddddddddddddddddddddddddddddddddddddddd"
	segCommitE = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	segCommitF = "ffffffffffffffffffffffffffffffffffffffff"
	segBase    = "0000000000000000000000000000000000000000"
)

type segEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
}

func newSegEnv(t *testing.T) *segEnv {
	t.Helper()
	f := newFixture(t)
	return &segEnv{
		t:       t,
		f:       f,
		project: f.external.addProject("example/app"),
	}
}

func (e *segEnv) unit(project external.ProjectID, title string) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: project, Kind: KindUnit, Title: title}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("ledger test: creating item: %v", err)
	}
	e.f.event(e.t, "", newEvent{Item: row.ID, Event: EventCreated})
	return row.ID
}

func (e *segEnv) boarded(item ItemID, commit, base string, commits []string) EventID {
	e.t.Helper()
	return e.f.event(e.t, "", newEvent{
		Item:    item,
		Event:   EventBoarded,
		Commit:  commit,
		Base:    base,
		Branch:  "segment",
		Commits: commits,
	})
}

func (e *segEnv) landed(item ItemID, commit, base string, commits []string) EventID {
	e.t.Helper()
	return e.f.event(e.t, "", newEvent{
		Item:    item,
		Event:   EventLanded,
		Commit:  commit,
		Base:    base,
		Commits: commits,
	})
}

func (e *segEnv) backfilledBoard(item ItemID, before EventID, commit, base string, commits []string) EventID {
	e.t.Helper()
	return e.f.event(e.t, "", newEvent{
		Item:    item,
		Event:   EventBoarded,
		Commit:  commit,
		Base:    base,
		Branch:  "segment",
		Before:  before,
		Commits: commits,
	})
}

func (e *segEnv) segmentCommitsOf(eventID EventID) []string {
	e.t.Helper()
	var rows []segmentCommitRow
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", eventID).Order(`"commit" ASC`).Find(&rows).Error
	})
	if err != nil {
		e.t.Fatalf("ledger test: loading segment commits for event %d: %v", eventID, err)
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Commit
	}
	return out
}

func (e *segEnv) lastSeq() int64 {
	e.t.Helper()
	var seq int64
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		seq, err = e.f.svc.LastSeq(tx)
		return err
	})
	if err != nil {
		e.t.Fatalf("ledger test: loading last sequence: %v", err)
	}
	return seq
}

func (e *segEnv) unitOf(project external.ProjectID, commit string) (ItemID, bool) {
	e.t.Helper()
	var id ItemID
	var ok bool
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		id, ok, err = e.f.svc.UnitOf(tx, project, commit)
		return err
	})
	if err != nil {
		e.t.Fatalf("ledger test: UnitOf(%d, %q): %v", project, commit, err)
	}
	return id, ok
}

func (e *segEnv) deleteEvent(eventID EventID, reason string) {
	e.t.Helper()
	at := e.f.clock.Now()
	err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		result := tx.Model(&eventRow{}).Where("id = ?", eventID).Updates(map[string]any{
			"deleted_at":    at,
			"deleted_by":    int64(1),
			"delete_reason": reason,
		})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("updated %d event rows", result.RowsAffected)
		}
		return tx.Where("event_id = ?", eventID).Delete(&segmentCommitRow{}).Error
	})
	if err != nil {
		e.t.Fatalf("ledger test: deleting event %d: %v", eventID, err)
	}
	var rows []eventRow
	if err := e.f.db.Where("id = ?", eventID).Limit(1).Find(&rows).Error; err != nil {
		e.t.Fatalf("ledger test: reloading deleted event %d: %v", eventID, err)
	}
	if len(rows) != 1 || rows[0].DeletedAt == nil || rows[0].DeletedBy == nil || rows[0].DeleteReason != reason {
		e.t.Fatalf("ledger test: deleted event %d rows = %+v, want deletion columns set", eventID, rows)
	}
}

func segSorted(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return out
}

type segResolution struct {
	commit external.Commit
	state  external.CommitState
	err    error
}

func segExists(full string) segResolution {
	return segResolution{commit: external.Commit{SHA: full}, state: external.CommitExists}
}

func segMissing() segResolution {
	return segResolution{state: external.CommitMissing}
}

func segInstallResolve(f *fixture, table map[string]segResolution) {
	f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		resolution, ok := table[sha]
		if !ok {
			return external.Commit{}, external.CommitMissing, nil
		}
		return resolution.commit, resolution.state, resolution.err
	}
}

type segLogRecord struct {
	level slog.Level
	attrs map[string]slog.Value
}

type segLogHandler struct {
	mu      sync.Mutex
	records []segLogRecord
}

func (h *segLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *segLogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]slog.Value)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, segLogRecord{level: r.Level, attrs: attrs})
	h.mu.Unlock()
	return nil
}

func (h *segLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *segLogHandler) WithGroup(string) slog.Handler { return h }

func (h *segLogHandler) warns() []segLogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []segLogRecord
	for _, record := range h.records {
		if record.level == slog.LevelWarn {
			out = append(out, record)
		}
	}
	return out
}

func segCtx(t *testing.T, h *segLogHandler) context.Context {
	t.Helper()
	return speedlog.WithLogger(t.Context(), slog.New(h))
}

// TestSegmentFillBackfill checks segment commits are backfilled for boarded and landed-with-base events only.
func TestSegmentFillBackfill(t *testing.T) {
	t.Parallel()
	e := newSegEnv(t)
	boardedUnit := e.unit(e.project, "boarded")
	landedBaseUnit := e.unit(e.project, "landed-with-base")
	landedNoBaseUnit := e.unit(e.project, "landed-without-base")
	doneUnit := e.unit(e.project, "already-computed")

	boardedID := e.boarded(boardedUnit, segTip1, segBase, nil)
	landedBaseID := e.landed(landedBaseUnit, segTip2, segBase, nil)
	landedNoBaseID := e.landed(landedNoBaseUnit, segCommitC, "", nil)
	doneID := e.boarded(doneUnit, segTip1, segBase, []string{segCommitA})

	segInstallResolve(e.f, map[string]segResolution{
		segBase: segExists(segBase),
		segTip1: segExists(segTip1),
		segTip2: segExists(segTip2),
	})
	calls := make(map[string]int)
	bases := make(map[string]string)
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		calls[tip]++
		bases[tip] = base
		switch tip {
		case segTip1:
			return []string{segTip1, segCommitC, segTip1, ""}, nil
		case segTip2:
			return []string{segTip2, segCommitB}, nil
		default:
			return nil, fmt.Errorf("unexpected tip %q", tip)
		}
	}

	beforeSeq := e.lastSeq()
	if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
		t.Fatalf("fillSegments: %v", err)
	}
	if got, want := segSorted(e.segmentCommitsOf(boardedID)), segSorted([]string{segTip1, segCommitC}); !reflect.DeepEqual(got, want) {
		t.Errorf("boarded segment commits = %v, want %v", got, want)
	}
	if got, want := segSorted(e.segmentCommitsOf(landedBaseID)), segSorted([]string{segTip2, segCommitB}); !reflect.DeepEqual(got, want) {
		t.Errorf("landed with base segment commits = %v, want %v", got, want)
	}
	if got := e.segmentCommitsOf(landedNoBaseID); len(got) != 0 {
		t.Errorf("landed without base segment commits = %v, want none", got)
	}
	if got := e.segmentCommitsOf(doneID); !reflect.DeepEqual(got, []string{segCommitA}) {
		t.Errorf("already computed segment commits = %v, want [%s]", got, segCommitA)
	}
	if len(calls) != 2 || calls[segTip1] != 1 || calls[segTip2] != 1 {
		t.Errorf("SegmentCommits calls = %v, want once for %s and %s", calls, segTip1, segTip2)
	}
	for tip, base := range bases {
		if base != segBase {
			t.Errorf("SegmentCommits base for %s = %q, want %q", tip, base, segBase)
		}
	}
	if got := e.f.external.callCount("ResolveCommit"); got != 4 {
		t.Errorf("ResolveCommit calls = %d, want 4", got)
	}
	if got := e.f.external.callCount("SegmentCommits"); got != 2 {
		t.Errorf("SegmentCommits calls = %d, want 2", got)
	}
	if got := e.lastSeq(); got != beforeSeq {
		t.Errorf("last change sequence = %d, want %d", got, beforeSeq)
	}
}

// TestSegmentFillMissingAndInvalid checks a missing tip or base, or an invalid-argument rejection, records only the registered tip.
func TestSegmentFillMissingAndInvalid(t *testing.T) {
	t.Parallel()

	t.Run("base missing records registered tip", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		shortTip := segTip1[:7]
		eventID := e.boarded(unit, shortTip, segBase, nil)
		segInstallResolve(e.f, map[string]segResolution{
			shortTip: segExists(segTip1),
			segBase:  segMissing(),
		})
		e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
			t.Error("SegmentCommits called when base is missing")
			return nil, nil
		}
		if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		if got := e.segmentCommitsOf(eventID); !reflect.DeepEqual(got, []string{shortTip}) {
			t.Errorf("segment commits = %v, want registered tip %q", got, shortTip)
		}
		if got := e.f.external.callCount("SegmentCommits"); got != 0 {
			t.Errorf("SegmentCommits calls = %d, want 0", got)
		}
	})

	t.Run("tip missing records registered tip", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		shortTip := segCommitC[:7]
		eventID := e.boarded(unit, shortTip, segBase, nil)
		segInstallResolve(e.f, map[string]segResolution{
			shortTip: segMissing(),
			segBase:  segExists(segBase),
		})
		e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
			t.Error("SegmentCommits called when tip is missing")
			return nil, nil
		}
		if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		if got := e.segmentCommitsOf(eventID); !reflect.DeepEqual(got, []string{shortTip}) {
			t.Errorf("segment commits = %v, want registered tip %q", got, shortTip)
		}
	})

	t.Run("invalid argument records registered tip", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		shortTip := segTip1[:7]
		eventID := e.boarded(unit, shortTip, segBase, nil)
		segInstallResolve(e.f, map[string]segResolution{
			shortTip: segExists(segTip1),
			segBase:  segExists(segBase),
		})
		var gotTip, gotBase string
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
			gotTip, gotBase = tip, base
			return nil, apperr.New(apperr.InvalidArgument, "base is not an ancestor of tip")
		}
		handler := &segLogHandler{}
		if err := e.f.svc.landing.fillSegments(segCtx(t, handler)); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		if gotTip != segTip1 || gotBase != segBase {
			t.Errorf("SegmentCommits args = (%q, %q), want (%q, %q)", gotTip, gotBase, segTip1, segBase)
		}
		if got := e.segmentCommitsOf(eventID); !reflect.DeepEqual(got, []string{shortTip}) {
			t.Errorf("segment commits = %v, want registered tip %q", got, shortTip)
		}
		if warns := handler.warns(); len(warns) != 0 {
			t.Errorf("warnings = %+v, want none", warns)
		}
	})
}

// TestSegmentFillDeferredWarns checks deferred backfills leave events for the next run and warn once per project until they succeed.
func TestSegmentFillDeferredWarns(t *testing.T) {
	t.Parallel()

	t.Run("resolve unknown warns once per project and retries", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		other := e.f.external.addProject("other/lib")
		u1 := e.unit(e.project, "first")
		u2 := e.unit(e.project, "second")
		uOther := e.unit(other, "other")
		first := e.boarded(u1, segTip1, segBase, nil)
		second := e.boarded(u2, segTip2, segBase, nil)
		otherEvent := e.boarded(uOther, segCommitC, segBase, nil)

		names := map[external.ProjectID]string{
			e.project: "example/app",
			other:     "other/lib",
		}
		e.f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
			return external.Project{ID: id, Name: names[id]}, nil
		}
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			return external.Commit{SHA: sha}, external.CommitUnknown, nil
		}
		handler := &segLogHandler{}
		if err := e.f.svc.landing.fillSegments(segCtx(t, handler)); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		for _, id := range []EventID{first, second, otherEvent} {
			if got := e.segmentCommitsOf(id); len(got) != 0 {
				t.Errorf("event %d segment commits = %v, want none after unknown", id, got)
			}
		}
		warns := handler.warns()
		if len(warns) != 2 {
			t.Fatalf("warnings = %+v, want one per project (2)", warns)
		}
		seenProjects := make(map[string]bool)
		for _, warn := range warns {
			project, ok := warn.attrs["project"]
			if !ok {
				t.Fatalf("warning %+v has no project attribute", warn)
			}
			seenProjects[project.String()] = true
			reason, ok := warn.attrs["reason"]
			if !ok || reason.String() == "" {
				t.Fatalf("warning %+v has no reason attribute", warn)
			}
		}
		if !seenProjects["example/app"] || !seenProjects["other/lib"] || len(seenProjects) != 2 {
			t.Errorf("warning projects = %v, want example/app and other/lib", seenProjects)
		}

		segInstallResolve(e.f, map[string]segResolution{
			segBase:    segExists(segBase),
			segTip1:    segExists(segTip1),
			segTip2:    segExists(segTip2),
			segCommitC: segExists(segCommitC),
		})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, _ string) ([]string, error) {
			return []string{tip}, nil
		}
		if err := e.f.svc.landing.fillSegments(segCtx(t, handler)); err != nil {
			t.Fatalf("fillSegments retry: %v", err)
		}
		for eventID, want := range map[EventID]string{first: segTip1, second: segTip2, otherEvent: segCommitC} {
			if got := e.segmentCommitsOf(eventID); !reflect.DeepEqual(got, []string{want}) {
				t.Errorf("event %d segment commits = %v, want [%s]", eventID, got, want)
			}
		}
		if got := len(handler.warns()); got != 2 {
			t.Errorf("warnings after success = %d, want unchanged 2", got)
		}
	})

	t.Run("resolve error leaves for next run", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		eventID := e.boarded(unit, segTip1, segBase, nil)
		segInstallResolve(e.f, map[string]segResolution{
			segTip1: segExists(segTip1),
			segBase: {err: errors.New("git read failed")},
		})
		handler := &segLogHandler{}
		if err := e.f.svc.landing.fillSegments(segCtx(t, handler)); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		if got := e.segmentCommitsOf(eventID); len(got) != 0 {
			t.Errorf("segment commits = %v, want none", got)
		}
		warns := handler.warns()
		if len(warns) != 1 {
			t.Fatalf("warnings = %+v, want 1", warns)
		}
		if reason := warns[0].attrs["reason"].String(); !strings.Contains(reason, "git read failed") {
			t.Errorf("warning reason = %q, want it to contain the error", reason)
		}
	})

	t.Run("segment commits error leaves for next run", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		eventID := e.boarded(unit, segTip1, segBase, nil)
		segInstallResolve(e.f, map[string]segResolution{
			segTip1: segExists(segTip1),
			segBase: segExists(segBase),
		})
		e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
			return nil, errors.New("git log failed")
		}
		handler := &segLogHandler{}
		if err := e.f.svc.landing.fillSegments(segCtx(t, handler)); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		if got := e.segmentCommitsOf(eventID); len(got) != 0 {
			t.Errorf("segment commits = %v, want none", got)
		}
		warns := handler.warns()
		if len(warns) != 1 {
			t.Fatalf("warnings = %+v, want 1", warns)
		}
		if reason := warns[0].attrs["reason"].String(); !strings.Contains(reason, "git log failed") {
			t.Errorf("warning reason = %q, want it to contain the error", reason)
		}

		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
			if tip != segTip1 || base != segBase {
				return nil, fmt.Errorf("unexpected args %s %s", tip, base)
			}
			return []string{segTip1, segCommitA}, nil
		}
		if err := e.f.svc.landing.fillSegments(segCtx(t, handler)); err != nil {
			t.Fatalf("fillSegments retry: %v", err)
		}
		if got, want := segSorted(e.segmentCommitsOf(eventID)), segSorted([]string{segTip1, segCommitA}); !reflect.DeepEqual(got, want) {
			t.Errorf("segment commits after retry = %v, want %v", got, want)
		}
		if got := len(handler.warns()); got != 1 {
			t.Errorf("warnings after retry = %d, want 1", got)
		}
	})
}

// TestSegmentFillSkipsDuringWrite checks backfill writes nothing when the event is deleted, already computed, changed kind, or loses its base before the write.
func TestSegmentFillSkipsDuringWrite(t *testing.T) {
	t.Parallel()

	t.Run("event deleted during backfill", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		eventID := e.boarded(unit, segTip1, segBase, nil)
		segInstallResolve(e.f, map[string]segResolution{
			segTip1: segExists(segTip1),
			segBase: segExists(segBase),
		})
		e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
			if err := e.f.db.Exec(
				"UPDATE events SET deleted_at = ?, deleted_by = ?, delete_reason = ? WHERE id = ?",
				time.Now().UTC(), int64(1), "deleted during backfill", int64(eventID),
			).Error; err != nil {
				t.Errorf("deleting event during backfill: %v", err)
			}
			return []string{segTip1, segCommitA}, nil
		}
		if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		if got := e.segmentCommitsOf(eventID); len(got) != 0 {
			t.Errorf("deleted event segment commits = %v, want none", got)
		}
	})

	t.Run("event already computed during backfill", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		eventID := e.boarded(unit, segTip1, segBase, nil)
		segInstallResolve(e.f, map[string]segResolution{
			segTip1: segExists(segTip1),
			segBase: segExists(segBase),
		})
		e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
			if err := e.f.db.Create(&segmentCommitRow{EventID: eventID, Commit: segCommitF}).Error; err != nil {
				t.Errorf("inserting segment commit during backfill: %v", err)
			}
			return []string{segTip1, segCommitA}, nil
		}
		if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		if got := e.segmentCommitsOf(eventID); !reflect.DeepEqual(got, []string{segCommitF}) {
			t.Errorf("segment commits = %v, want existing [%s]", got, segCommitF)
		}
	})

	t.Run("event kind changed during backfill", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		eventID := e.boarded(unit, segTip1, segBase, nil)
		segInstallResolve(e.f, map[string]segResolution{
			segTip1: segExists(segTip1),
			segBase: segExists(segBase),
		})
		e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
			if err := e.f.db.Model(&eventRow{}).Where("id = ?", eventID).Update("event", EventUnboarded).Error; err != nil {
				t.Errorf("changing event kind during backfill: %v", err)
			}
			return []string{segTip1, segCommitA}, nil
		}
		if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		if got := e.segmentCommitsOf(eventID); len(got) != 0 {
			t.Errorf("changed event segment commits = %v, want none", got)
		}
	})

	t.Run("landed base cleared during backfill", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		eventID := e.landed(unit, segTip1, segBase, nil)
		segInstallResolve(e.f, map[string]segResolution{
			segTip1: segExists(segTip1),
			segBase: segExists(segBase),
		})
		e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
			if err := e.f.db.Model(&eventRow{}).Where("id = ?", eventID).Update("base", "").Error; err != nil {
				t.Errorf("clearing landed base during backfill: %v", err)
			}
			return []string{segTip1, segCommitA}, nil
		}
		if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
			t.Fatalf("fillSegments: %v", err)
		}
		if got := e.segmentCommitsOf(eventID); len(got) != 0 {
			t.Errorf("cleared landed base segment commits = %v, want none", got)
		}
	})
}

// TestSegmentFillWriteFault checks a failed segment-commit write rolls back and the first complete run writes the commits once.
func TestSegmentFillWriteFault(t *testing.T) {
	t.Parallel()
	e := newSegEnv(t)
	unit := e.unit(e.project, "unit")
	eventID := e.boarded(unit, segTip1, segBase, nil)
	segInstallResolve(e.f, map[string]segResolution{
		segTip1: segExists(segTip1),
		segBase: segExists(segBase),
	})
	e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
		return []string{segTip1, segCommitA}, nil
	}
	beforeSeq := e.lastSeq()
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		return e.f.svc.landing.fillSegments(t.Context())
	})
	if got, want := segSorted(e.segmentCommitsOf(eventID)), segSorted([]string{segTip1, segCommitA}); !reflect.DeepEqual(got, want) {
		t.Errorf("segment commits after write fault = %v, want %v", got, want)
	}
	if got := e.lastSeq(); got != beforeSeq {
		t.Errorf("last change sequence = %d, want %d", got, beforeSeq)
	}
}

// TestSegmentFillCancelDuringExternalCall checks a context cancelled during SegmentCommits stops backfill without warning and writes no commits.
func TestSegmentFillCancelDuringExternalCall(t *testing.T) {
	t.Parallel()
	e := newSegEnv(t)
	unit := e.unit(e.project, "unit")
	eventID := e.boarded(unit, segTip1, segBase, nil)
	segInstallResolve(e.f, map[string]segResolution{
		segTip1: segExists(segTip1),
		segBase: segExists(segBase),
	})
	handler := &segLogHandler{}
	ctx, cancel := context.WithCancel(segCtx(t, handler))
	defer cancel()
	entered := make(chan struct{})
	e.f.external.SegmentCommitsFn = func(ctx context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- e.f.svc.landing.fillSegments(ctx) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for SegmentCommits")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("fillSegments error = %v, want context canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for fillSegments to return")
	}
	if got := e.segmentCommitsOf(eventID); len(got) != 0 {
		t.Errorf("segment commits = %v, want none", got)
	}
	if warns := handler.warns(); len(warns) != 0 {
		t.Errorf("warnings = %+v, want none", warns)
	}
}

// TestUnitOfDirectLanded checks UnitOf resolves direct landed commits, abbreviations, project scope, and excludes deleted, empty, and unknown commits.
func TestUnitOfDirectLanded(t *testing.T) {
	t.Parallel()
	e := newSegEnv(t)
	other := e.f.external.addProject("other/lib")
	u1 := e.unit(e.project, "u1")
	u2 := e.unit(e.project, "u2")
	uOther := e.unit(other, "other")
	uDeleted := e.unit(e.project, "deleted")

	e.landed(u1, segTip1, "", nil)
	e.landed(u2, segTip2[:7], "", nil)
	e.landed(uOther, segTip1, "", nil)
	deletedEvent := e.landed(uDeleted, segCommitC, "", nil)
	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Model(&eventRow{}).Where("id = ?", deletedEvent).Updates(map[string]any{
			"deleted_at":    e.f.clock.Now(),
			"deleted_by":    int64(1),
			"delete_reason": "wrong",
		}).Error
	}); err != nil {
		t.Fatalf("deleting landed event: %v", err)
	}

	if id, ok := e.unitOf(e.project, segTip1); !ok || id != u1 {
		t.Errorf("UnitOf(%s) = %d, %v, want %d, true", segTip1, id, ok, u1)
	}
	if id, ok := e.unitOf(e.project, segTip1[:7]); !ok || id != u1 {
		t.Errorf("UnitOf(%s) = %d, %v, want %d, true", segTip1[:7], id, ok, u1)
	}
	if id, ok := e.unitOf(e.project, segTip2); !ok || id != u2 {
		t.Errorf("UnitOf(%s) = %d, %v, want %d, true", segTip2, id, ok, u2)
	}
	if id, ok := e.unitOf(other, segTip1); !ok || id != uOther {
		t.Errorf("UnitOf(other, %s) = %d, %v, want %d, true", segTip1, id, ok, uOther)
	}
	if id, ok := e.unitOf(e.project, segCommitC); ok {
		t.Errorf("UnitOf(deleted landed commit) = %d, true, want not found", id)
	}
	if id, ok := e.unitOf(e.project, ""); ok {
		t.Errorf("UnitOf(empty) = %d, true, want not found", id)
	}
	if id, ok := e.unitOf(e.project, "9999999"); ok {
		t.Errorf("UnitOf(missing) = %d, true, want not found", id)
	}
}

// TestUnitOfSegmentCommits checks UnitOf falls back to segment commits, including abbreviated tips and landed-with-base events, while respecting deletion and projects.
func TestUnitOfSegmentCommits(t *testing.T) {
	t.Parallel()
	e := newSegEnv(t)
	other := e.f.external.addProject("other/lib")
	uSeg := e.unit(e.project, "seg")
	uLanded := e.unit(e.project, "landed")
	uShort := e.unit(e.project, "short")
	uDeleted := e.unit(e.project, "deleted")
	uLandedBase := e.unit(e.project, "landed-base")
	uOther := e.unit(other, "other")

	e.boarded(uSeg, segTip1, segBase, []string{segCommitA, segCommitB})
	e.landed(uLanded, segCommitA, "", nil)
	e.boarded(uShort, segTip2, segBase, []string{segCommitC[:7]})
	deletedEvent := e.boarded(uDeleted, segBase, segBase, []string{segCommitD})
	e.landed(uLandedBase, segTip2, segBase, []string{segCommitE, segTip2})
	e.boarded(uOther, segTip1, segBase, []string{segCommitA})

	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Model(&eventRow{}).Where("id = ?", deletedEvent).Updates(map[string]any{
			"deleted_at":    e.f.clock.Now(),
			"deleted_by":    int64(1),
			"delete_reason": "wrong",
		}).Error
	}); err != nil {
		t.Fatalf("deleting boarded event: %v", err)
	}

	if id, ok := e.unitOf(e.project, segCommitA); !ok || id != uLanded {
		t.Errorf("UnitOf(%s) = %d, %v, want direct landed %d", segCommitA, id, ok, uLanded)
	}
	if id, ok := e.unitOf(e.project, segCommitB); !ok || id != uSeg {
		t.Errorf("UnitOf(%s) = %d, %v, want %d", segCommitB, id, ok, uSeg)
	}
	if id, ok := e.unitOf(e.project, segCommitC); !ok || id != uShort {
		t.Errorf("UnitOf(%s) = %d, %v, want abbreviated stored commit %d", segCommitC, id, ok, uShort)
	}
	if id, ok := e.unitOf(e.project, segCommitD); ok {
		t.Errorf("UnitOf(deleted event commit) = %d, true, want not found", id)
	}
	if id, ok := e.unitOf(e.project, segCommitE); !ok || id != uLandedBase {
		t.Errorf("UnitOf(%s) = %d, %v, want landed-with-base unit %d", segCommitE, id, ok, uLandedBase)
	}
	if id, ok := e.unitOf(other, segCommitA); !ok || id != uOther {
		t.Errorf("UnitOf(other, %s) = %d, %v, want %d", segCommitA, id, ok, uOther)
	}
	if id, ok := e.unitOf(other, segCommitB); ok {
		t.Errorf("UnitOf(other, %s) = %d, true, want not found", segCommitB, id)
	}
}

// TestUnitOfSameTipLatest checks UnitOf keeps only the latest segment event per unit and tip in ledger order.
func TestUnitOfSameTipLatest(t *testing.T) {
	t.Parallel()

	t.Run("later event replaces earlier same tip", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		e.boarded(unit, segTip1, segBase, []string{segCommitA})
		e.boarded(unit, segTip1[:7], segBase, []string{segCommitB})

		if id, ok := e.unitOf(e.project, segCommitA); ok {
			t.Errorf("UnitOf(earlier segment commit) = %d, true, want not found", id)
		}
		if id, ok := e.unitOf(e.project, segCommitB); !ok || id != unit {
			t.Errorf("UnitOf(latest segment commit) = %d, %v, want %d, true", id, ok, unit)
		}
	})

	t.Run("position order decides latest", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		original := e.boarded(unit, segTip1, segBase, []string{segCommitB})
		backfilled := e.backfilledBoard(unit, original, segTip1, segBase, []string{segCommitA})
		if backfilled <= original {
			t.Fatalf("backfilled event id = %d, want greater than original %d", backfilled, original)
		}
		if id, ok := e.unitOf(e.project, segCommitA); ok {
			t.Errorf("UnitOf(backfilled earlier event commit) = %d, true, want not found", id)
		}
		if id, ok := e.unitOf(e.project, segCommitB); !ok || id != unit {
			t.Errorf("UnitOf(later position commit) = %d, %v, want %d, true", id, ok, unit)
		}
	})

	t.Run("landed without segment commits does not replace boarded", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		unit := e.unit(e.project, "unit")
		e.boarded(unit, segTip1, segBase, []string{segCommitA, segCommitB})
		e.landed(unit, segTip1, "", nil)

		for _, commit := range []string{segCommitA, segCommitB} {
			if id, ok := e.unitOf(e.project, commit); !ok || id != unit {
				t.Errorf("UnitOf(%s) = %d, %v, want %d, true", commit, id, ok, unit)
			}
		}
		if id, ok := e.unitOf(e.project, segTip1); !ok || id != unit {
			t.Errorf("UnitOf(landed tip) = %d, %v, want %d, true", id, ok, unit)
		}
	})
}

// TestUnitOfOverlapEarlierEvent checks overlapping segments resolve to the unit whose event was registered earliest.
func TestUnitOfOverlapEarlierEvent(t *testing.T) {
	t.Parallel()
	e := newSegEnv(t)
	smallItem := e.unit(e.project, "small-item-id")
	bigItem := e.unit(e.project, "big-item-id")
	eventA := e.boarded(bigItem, segTip1, segBase, []string{segCommitA, segCommitB})
	eventB := e.boarded(smallItem, segTip2, segBase, []string{segCommitA, segCommitC})
	if eventA >= eventB {
		t.Fatalf("event A id = %d, want less than event B id %d", eventA, eventB)
	}
	if smallItem >= bigItem {
		t.Fatalf("item ids = %d, %d, want small < big", smallItem, bigItem)
	}

	mixedUnit := e.unit(e.project, "mixed")
	mixedEvent := e.landed(mixedUnit, segTip1, segBase, []string{segCommitA, segCommitD})
	if mixedEvent <= eventB {
		t.Fatalf("mixed event id = %d, want greater than %d", mixedEvent, eventB)
	}

	if id, ok := e.unitOf(e.project, segCommitA); !ok || id != bigItem {
		t.Errorf("UnitOf(overlap) = %d, %v, want earlier event's unit %d", id, ok, bigItem)
	}
	if id, ok := e.unitOf(e.project, segCommitB); !ok || id != bigItem {
		t.Errorf("UnitOf(%s) = %d, %v, want %d", segCommitB, id, ok, bigItem)
	}
	if id, ok := e.unitOf(e.project, segCommitC); !ok || id != smallItem {
		t.Errorf("UnitOf(%s) = %d, %v, want %d", segCommitC, id, ok, smallItem)
	}
	if id, ok := e.unitOf(e.project, segCommitD); !ok || id != mixedUnit {
		t.Errorf("UnitOf(%s) = %d, %v, want %d", segCommitD, id, ok, mixedUnit)
	}
}

// TestUnitOfPreviousSegmentNotBoarded checks an unrecorded previous segment is not claimed, including after a wrong base is deleted and registered correctly.
func TestUnitOfPreviousSegmentNotBoarded(t *testing.T) {
	t.Parallel()

	t.Run("correct base does not claim previous segment", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		prevUnit := e.unit(e.project, "previous")
		laterUnit := e.unit(e.project, "later")
		e.landed(prevUnit, segCommitB, "", nil)
		e.boarded(laterUnit, segTip1, segCommitB, []string{segCommitC})
		e.landed(laterUnit, segTip1, "", nil)

		if id, ok := e.unitOf(e.project, segCommitA); ok {
			t.Errorf("UnitOf(previous unrecorded commit) = %d, true, want not found", id)
		}
		if id, ok := e.unitOf(e.project, segCommitB); !ok || id != prevUnit {
			t.Errorf("UnitOf(previous landed commit) = %d, %v, want %d, true", id, ok, prevUnit)
		}
		if id, ok := e.unitOf(e.project, segCommitC); !ok || id != laterUnit {
			t.Errorf("UnitOf(later commit) = %d, %v, want %d, true", id, ok, laterUnit)
		}
	})

	t.Run("wrong base deleted and re-registered correctly", func(t *testing.T) {
		t.Parallel()
		e := newSegEnv(t)
		prevUnit := e.unit(e.project, "previous")
		laterUnit := e.unit(e.project, "later")
		e.landed(prevUnit, segCommitB, "", nil)
		wrong := e.boarded(laterUnit, segTip1, segBase, []string{segCommitA, segCommitB, segCommitC})

		if id, ok := e.unitOf(e.project, segCommitA); !ok || id != laterUnit {
			t.Errorf("UnitOf(previous commit under wrong base) = %d, %v, want %d, true", id, ok, laterUnit)
		}
		e.deleteEvent(wrong, "base written wrong")

		if id, ok := e.unitOf(e.project, segCommitA); ok {
			t.Errorf("UnitOf(previous commit after delete) = %d, true, want not found", id)
		}
		e.boarded(laterUnit, segTip1, segCommitB, []string{segCommitC})
		e.landed(laterUnit, segTip1, "", nil)

		if id, ok := e.unitOf(e.project, segCommitA); ok {
			t.Errorf("UnitOf(previous commit after re-register) = %d, true, want not found", id)
		}
		if id, ok := e.unitOf(e.project, segCommitB); !ok || id != prevUnit {
			t.Errorf("UnitOf(previous landed commit after re-register) = %d, %v, want %d, true", id, ok, prevUnit)
		}
		if id, ok := e.unitOf(e.project, segCommitC); !ok || id != laterUnit {
			t.Errorf("UnitOf(later commit after re-register) = %d, %v, want %d, true", id, ok, laterUnit)
		}
	})
}
