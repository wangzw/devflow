package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const (
	recFullC1    = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	recFullC2    = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	recFullBase  = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	recFullTip   = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	recFullMid   = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
	recFullOther = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
)

type recEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
}

func newRecEnv(t *testing.T) *recEnv {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		if p, ok := f.external.projectByID(id); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
	}
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		if p, ok := f.external.projectByName(name); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
	}
	f.sessions.add("architect-a", project)
	return &recEnv{t: t, f: f, project: project}
}

func recMust(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (e *recEnv) addProject(name string) external.ProjectID {
	return e.f.external.addProject(name)
}

func (e *recEnv) session(name string) session.SessionID {
	return e.f.sessions.add(name, e.project)
}

func (e *recEnv) item(kind Kind, parent ItemID, title string, issue int) ItemID {
	return e.itemIn(e.project, kind, parent, title, issue)
}

func (e *recEnv) itemIn(project external.ProjectID, kind Kind, parent ItemID, title string, issue int) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: project, Kind: kind, Title: title}
	if parent != 0 {
		p := parent
		row.Parent = &p
	}
	if issue != 0 {
		n := issue
		row.Issue = &n
	}
	recMust(e.t, e.f.db.Create(&row).Error, "creating item")
	e.f.event(e.t, "architect-a", newEvent{Item: row.ID, Event: EventCreated})
	return row.ID
}

func (e *recEnv) event(as string, ev newEvent) EventID {
	e.t.Helper()
	return e.f.event(e.t, as, ev)
}

func (e *recEnv) record(as string, in ledgerRecordInput) toolResult {
	e.t.Helper()
	return e.f.call(e.t, as, "record", in)
}

func (e *recEnv) recordRaw(as string, body json.RawMessage) toolResult {
	e.t.Helper()
	return e.f.call(e.t, as, "record", body)
}

func (e *recEnv) events(id ItemID) []eventRow {
	e.t.Helper()
	var rows []eventRow
	recMust(e.t, e.f.db.Where("item_id = ?", id).Order("position ASC").Find(&rows).Error, "loading events")
	return rows
}

func (e *recEnv) itemRow(id ItemID) itemRow {
	e.t.Helper()
	var rows []itemRow
	recMust(e.t, e.f.db.Where("id = ?", id).Limit(1).Find(&rows).Error, "loading item")
	if len(rows) != 1 {
		e.t.Fatalf("item %d has %d rows", id, len(rows))
	}
	return rows[0]
}

func (e *recEnv) metrics(id ItemID) []metricRow {
	e.t.Helper()
	var rows []metricRow
	recMust(e.t, e.f.db.Where("item_id = ?", id).Order("at ASC, name ASC").Find(&rows).Error, "loading metrics")
	return rows
}

func (e *recEnv) changes(after int64) []changeRow {
	e.t.Helper()
	var rows []changeRow
	recMust(e.t, e.f.db.Where("seq > ?", after).Order("seq ASC").Find(&rows).Error, "loading changes")
	return rows
}

func (e *recEnv) segments(eventID EventID) []segmentCommitRow {
	e.t.Helper()
	var rows []segmentCommitRow
	recMust(e.t, e.f.db.Where("event_id = ?", eventID).Find(&rows).Error, "loading segment commits")
	return rows
}

func (e *recEnv) loadItem(id ItemID) Item {
	e.t.Helper()
	var result Item
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		items, err := e.f.svc.loadItems(tx, id)
		if err != nil {
			return err
		}
		result = items[0]
		return nil
	})
	recMust(e.t, err, "loading item")
	return result
}

func (e *recEnv) stepMet(id ItemID, step Step) bool {
	e.t.Helper()
	var met bool
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		b, err := e.f.svc.loadBook(tx, id)
		if err != nil {
			return err
		}
		met = stepMet(b, id, step)
		return nil
	})
	recMust(e.t, err, "checking dependency")
	return met
}

func (e *recEnv) lastSeq() int64 {
	e.t.Helper()
	var rows []changeRow
	recMust(e.t, e.f.db.Order("seq DESC").Limit(1).Find(&rows).Error, "loading last sequence")
	if len(rows) == 0 {
		return 0
	}
	return rows[0].Seq
}

func (e *recEnv) deleteEvent(id EventID, by session.SessionID, reason string) {
	e.t.Helper()
	values := map[string]any{"deleted_at": e.f.clock.Now(), "delete_reason": reason}
	if by != 0 {
		values["deleted_by"] = by
	}
	recMust(e.t, e.f.db.Model(&eventRow{}).Where("id = ?", id).Updates(values).Error, "deleting event")
}

func recMetric(name string, value float64) ledgerRecordMetric {
	v := value
	return ledgerRecordMetric{Name: name, Value: &v}
}

func recBefore(id EventID) *int64 {
	value := int64(id)
	return &value
}

func recResolveTable(e *recEnv, table map[string]string) {
	e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		if full, ok := table[sha]; ok {
			return external.Commit{SHA: full}, external.CommitExists, nil
		}
		return external.Commit{}, external.CommitMissing, nil
	}
}

func recDecode(t *testing.T, res toolResult) ledgerRecordOutput {
	t.Helper()
	if res.Status != http.StatusOK || res.Code != "" {
		t.Fatalf("record status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	var out ledgerRecordOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding record response %s: %v", res.Body, err)
	}
	return out
}

func recRequireError(t *testing.T, res toolResult, want apperr.Code) string {
	t.Helper()
	if res.Status < 400 {
		t.Fatalf("record status = %d, want an error; body = %s", res.Status, res.Body)
	}
	if res.Code != want {
		t.Fatalf("record error code = %q, want %q; status = %d; body = %s", res.Code, want, res.Status, res.Body)
	}
	if status := apperr.Status(want); res.Status != status {
		t.Fatalf("record status = %d, want %d for code %q", res.Status, status, want)
	}
	var problem struct {
		Type   string `json:"type"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(res.Body, &problem); err != nil {
		t.Fatalf("decoding problem %s: %v", res.Body, err)
	}
	return problem.Detail
}

func recRequireUnchanged(t *testing.T, e *recEnv, before string) {
	t.Helper()
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Fatalf("failed call changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestRecordEventsRequirement008 checks that every event in the design table can
// be recorded on each kind it applies to with its content, time and recorder.
func TestRecordEventsRequirement008(t *testing.T) {
	t.Parallel()
	type eventCase struct {
		name       string
		kind       Kind
		needParent bool
		in         ledgerRecordInput
		commit     string
		base       string
		branch     string
		note       string
		assigneeTo string
		segment    bool
		wantStatus string
	}
	cases := []eventCase{
		{name: "dispatched", kind: KindUnit, in: ledgerRecordInput{Event: EventDispatched, Assignee: "engineer-1"}, assigneeTo: "engineer-1", wantStatus: "Dispatched"},
		{name: "replanned", kind: KindUnit, in: ledgerRecordInput{Event: EventReplanned, Note: "change plan"}, note: "change plan", wantStatus: "Created"},
		{name: "started unit", kind: KindUnit, in: ledgerRecordInput{Event: EventStarted, Branch: "feature/a"}, branch: "feature/a", wantStatus: "In progress"},
		{name: "started work item", kind: KindWorkItem, needParent: true, in: ledgerRecordInput{Event: EventStarted, Branch: "feature/wi"}, branch: "feature/wi", wantStatus: "In progress"},
		{name: "submitted commit", kind: KindUnit, in: ledgerRecordInput{Event: EventSubmitted, Commit: "abcdef1"}, commit: recFullC1, wantStatus: "Submitted"},
		{name: "submitted note", kind: KindUnit, in: ledgerRecordInput{Event: EventSubmitted, Note: "no commit"}, note: "no commit", wantStatus: "Submitted"},
		{name: "returned", kind: KindUnit, in: ledgerRecordInput{Event: EventReturned, Commit: "abcdef1", Note: "fix"}, commit: recFullC1, note: "fix", wantStatus: "Returned"},
		{name: "approved", kind: KindUnit, in: ledgerRecordInput{Event: EventApproved, Commit: "abcdef1"}, commit: recFullC1, wantStatus: "Approved"},
		{
			name: "boarded", kind: KindUnit,
			in:     ledgerRecordInput{Event: EventBoarded, Branch: "segment-1", Commit: "abcdef1", Base: "1234567"},
			commit: recFullC1, base: recFullBase, branch: "segment-1", segment: true, wantStatus: "Boarded",
		},
		{name: "unboarded", kind: KindUnit, in: ledgerRecordInput{Event: EventUnboarded, Note: "left"}, note: "left", wantStatus: "Unboarded"},
		{name: "landed", kind: KindUnit, in: ledgerRecordInput{Event: EventLanded, Commit: "abcdef1"}, commit: recFullC1, wantStatus: "Landed"},
		{name: "completed task", kind: KindTask, in: ledgerRecordInput{Event: EventCompleted}, wantStatus: "Completed"},
		{name: "completed unit", kind: KindUnit, in: ledgerRecordInput{Event: EventCompleted}, wantStatus: "Completed"},
		{name: "completed work item", kind: KindWorkItem, needParent: true, in: ledgerRecordInput{Event: EventCompleted}, wantStatus: "Completed"},
		{name: "withdrawn task", kind: KindTask, in: ledgerRecordInput{Event: EventWithdrawn, Note: "stop"}, note: "stop", wantStatus: "Withdrawn"},
		{name: "withdrawn unit", kind: KindUnit, in: ledgerRecordInput{Event: EventWithdrawn, Note: "stop"}, note: "stop", wantStatus: "Withdrawn"},
		{name: "withdrawn work item", kind: KindWorkItem, needParent: true, in: ledgerRecordInput{Event: EventWithdrawn, Note: "stop"}, note: "stop", wantStatus: "Withdrawn"},
		{name: "reopened task", kind: KindTask, in: ledgerRecordInput{Event: EventReopened, Note: "resume"}, note: "resume", wantStatus: "Reopened"},
		{name: "reopened unit", kind: KindUnit, in: ledgerRecordInput{Event: EventReopened, Note: "resume"}, note: "resume", wantStatus: "Reopened"},
		{name: "reopened work item", kind: KindWorkItem, needParent: true, in: ledgerRecordInput{Event: EventReopened, Note: "resume"}, note: "resume", wantStatus: "Reopened"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newRecEnv(t)
			e.session("engineer-1")
			recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
			e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
				return []string{tip, recFullMid}, nil
			}
			var itemID ItemID
			if tc.needParent {
				parent := e.item(KindUnit, 0, "parent", 0)
				itemID = e.item(tc.kind, parent, "item", 0)
			} else {
				itemID = e.item(tc.kind, 0, "item", 0)
			}
			e.f.clock.Advance(2 * time.Minute)
			at := e.f.clock.Now()
			tc.in.Items = []string{fmt.Sprint(itemID)}
			out := recDecode(t, e.record("engineer-1", tc.in))
			if len(out.Records) != 1 {
				t.Fatalf("records = %d, want 1", len(out.Records))
			}
			rec := out.Records[0]
			if rec.Event != tc.in.Event || rec.Duplicate || !rec.At.Equal(at) {
				t.Fatalf("record = %+v, want event %s at %v not duplicate", rec, tc.in.Event, at)
			}
			if rec.Item.ID != int64(itemID) || rec.Item.Kind != tc.kind || rec.Item.Title != "item" || rec.Item.Status != tc.wantStatus {
				t.Fatalf("record item = %+v, want id %d kind %s status %q", rec.Item, itemID, tc.kind, tc.wantStatus)
			}
			rows := e.events(itemID)
			last := rows[len(rows)-1]
			if last.ID != EventID(rec.EventID) || last.Event != tc.in.Event {
				t.Fatalf("last event = %+v, want id %d event %s", last, rec.EventID, tc.in.Event)
			}
			if last.By == nil || *last.By != e.session("engineer-1") {
				t.Fatalf("last event by = %v, want engineer-1", last.By)
			}
			if !last.At.Equal(at) {
				t.Fatalf("last event at = %v, want %v", last.At, at)
			}
			if last.Commit != tc.commit || last.Base != tc.base || last.Branch != tc.branch || last.Note != tc.note {
				t.Fatalf("last event fields = {commit:%q base:%q branch:%q note:%q}, want %+v", last.Commit, last.Base, last.Branch, last.Note, tc)
			}
			if tc.assigneeTo != "" {
				id, err := e.f.sessions.ByName(e.f.db, tc.assigneeTo)
				recMust(t, err, "looking up assignee")
				if last.Assignee == nil || *last.Assignee != id.ID {
					t.Fatalf("last event assignee = %v, want %s (%d)", last.Assignee, tc.assigneeTo, id.ID)
				}
			}
			segs := e.segments(EventID(rec.EventID))
			if tc.segment {
				if len(segs) != 2 {
					t.Fatalf("segment commits = %+v, want 2", segs)
				}
			} else if len(segs) != 0 {
				t.Fatalf("segment commits = %+v, want none", segs)
			}
		})
	}
}

// TestRecordEventDoesNotApplyRequirement009 checks event applicability errors
// and that the detail names the kinds the event applies to and the item index.
func TestRecordEventDoesNotApplyRequirement009(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		kind      Kind
		parent    bool
		event     Event
		in        ledgerRecordInput
		contained []string
	}{
		{name: "submitted on task", kind: KindTask, event: EventSubmitted, in: ledgerRecordInput{Event: EventSubmitted, Commit: "abcdef1"}, contained: []string{"Unit"}},
		{
			name: "boarded on work item", kind: KindWorkItem, parent: true, event: EventBoarded,
			in: ledgerRecordInput{Event: EventBoarded, Branch: "s", Commit: "abcdef1", Base: "1234567"}, contained: []string{"Unit"},
		},
		{name: "started on task", kind: KindTask, event: EventStarted, in: ledgerRecordInput{Event: EventStarted}, contained: []string{"Unit", "Work item"}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newRecEnv(t)
			var itemID ItemID
			if tc.parent {
				unit := e.item(KindUnit, 0, "unit", 0)
				itemID = e.item(tc.kind, unit, "item", 0)
			} else {
				itemID = e.item(tc.kind, 0, "item", 0)
			}
			before := dbtest.Dump(t, e.f.db)
			tc.in.Items = []string{fmt.Sprint(itemID)}
			detail := recRequireError(t, e.record("architect-a", tc.in), apperr.EventNotApplicable)
			for _, want := range tc.contained {
				if !strings.Contains(detail, want) {
					t.Errorf("detail %q does not mention %q", detail, want)
				}
			}
			if !strings.Contains(detail, "item 1") {
				t.Errorf("detail %q does not name the item", detail)
			}
			recRequireUnchanged(t, e, before)
		})
	}

	t.Run("second item names its index", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		task := e.item(KindTask, 0, "task", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit), fmt.Sprint(task)},
			Event: EventSubmitted,
			Note:  "no commit",
		}
		detail := recRequireError(t, e.record("architect-a", in), apperr.EventNotApplicable)
		if !strings.Contains(detail, "item 2 (items[1])") || !strings.Contains(detail, "Unit") {
			t.Errorf("detail = %q, want second item and unit", detail)
		}
		recRequireUnchanged(t, e, before)
	})
}

// TestRecordValidationTable checks every row of the validation table in the
// design and that a rejected call leaves the database unchanged.
func TestRecordValidationTable(t *testing.T) {
	t.Parallel()

	t.Run("missing item", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{"99999"}, Event: EventCompleted}
		recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		recRequireUnchanged(t, e, before)
	})
	t.Run("issue not recorded", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{"#999"}, Event: EventCompleted}
		recRequireError(t, e.record("architect-a", in), apperr.NotRecorded)
		recRequireUnchanged(t, e, before)
	})
	t.Run("event not applicable", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		task := e.item(KindTask, 0, "task", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(task)}, Event: EventSubmitted, Note: "x"}
		recRequireError(t, e.record("architect-a", in), apperr.EventNotApplicable)
		recRequireUnchanged(t, e, before)
	})
	t.Run("unknown assignee", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "ghost"}
		recRequireError(t, e.record("architect-a", in), apperr.UnknownSession)
		recRequireUnchanged(t, e, before)
	})
	t.Run("commit not found", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			return external.Commit{}, external.CommitMissing, nil
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1"}
		recRequireError(t, e.record("architect-a", in), apperr.CommitNotFound)
		recRequireUnchanged(t, e, before)
	})
	t.Run("base not found", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			if sha == "abcdef1" {
				return external.Commit{SHA: recFullC1}, external.CommitExists, nil
			}
			return external.Commit{}, external.CommitMissing, nil
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventBoarded,
			Branch: "segment-1", Commit: "abcdef1", Base: "1234567",
		}
		recRequireError(t, e.record("architect-a", in), apperr.CommitNotFound)
		recRequireUnchanged(t, e, before)
	})
	t.Run("base is commit", func(t *testing.T) {
		t.Parallel()
		for _, event := range []Event{EventBoarded, EventLanded} {
			for _, spelling := range []struct {
				name         string
				commit, base string
			}{
				{name: "same spelling", commit: recFullC1, base: recFullC1},
				{name: "full and abbreviation", commit: recFullC1, base: "c1c1c1c"},
			} {
				event := event
				spelling := spelling
				t.Run(string(event)+"/"+spelling.name, func(t *testing.T) {
					t.Parallel()
					e := newRecEnv(t)
					unit := e.item(KindUnit, 0, "unit", 0)
					e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
						if sha == recFullC1 || sha == "c1c1c1c" {
							return external.Commit{SHA: recFullC1}, external.CommitExists, nil
						}
						return external.Commit{}, external.CommitMissing, nil
					}
					e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
						t.Error("SegmentCommits called when base equals commit")
						return nil, apperr.New(apperr.ExternalUnavailable, "external system unavailable")
					}
					before := dbtest.Dump(t, e.f.db)
					in := ledgerRecordInput{
						Items: []string{fmt.Sprint(unit)}, Event: event,
						Commit: spelling.commit, Base: spelling.base,
					}
					if event == EventBoarded {
						in.Branch = "segment-1"
					}
					recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
					if e.f.external.callCount("SegmentCommits") != 0 {
						t.Fatalf("SegmentCommits calls = %d, want 0", e.f.external.callCount("SegmentCommits"))
					}
					recRequireUnchanged(t, e, before)
				})
			}
		}
	})
	t.Run("base not ancestor", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			return nil, apperr.New(apperr.InvalidArgument, "base is not an ancestor of commit")
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventBoarded,
			Branch: "segment-1", Commit: "abcdef1", Base: "1234567",
		}
		detail := recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		if detail != "base is not an ancestor of commit" {
			t.Errorf("detail = %q, want external detail unchanged", detail)
		}
		recRequireUnchanged(t, e, before)
	})
	t.Run("before missing", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "x", Before: recBefore(99999)}
		recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		recRequireUnchanged(t, e, before)
	})
	t.Run("before other item", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		other := e.item(KindUnit, 0, "other", 0)
		otherEvent := e.event("architect-a", newEvent{Item: other, Event: EventReplanned, Note: "x"})
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "x", Before: recBefore(otherEvent)}
		recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		recRequireUnchanged(t, e, before)
	})
	t.Run("before created", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		created := e.events(unit)[0].ID
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "x", Before: recBefore(created)}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		recRequireUnchanged(t, e, before)
	})
	t.Run("before deleted", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		replanned := e.event("architect-a", newEvent{Item: unit, Event: EventReplanned, Note: "x"})
		e.deleteEvent(replanned, e.session("architect-a"), "wrong")
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "y", Before: recBefore(replanned)}
		recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		recRequireUnchanged(t, e, before)
	})
}

// TestRecordAcceptsPossiblyTrue checks events that break the usual order or
// depend on unreadable external systems are still recorded.
func TestRecordAcceptsPossiblyTrue(t *testing.T) {
	t.Parallel()

	t.Run("approved without submitted", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventApproved}
		out := recDecode(t, e.record("architect-a", in))
		if len(out.Records) != 1 || out.Records[0].Item.Status != "Approved" {
			t.Fatalf("records = %+v, want approved unit", out.Records)
		}
	})
	t.Run("unmet dependency", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		other := e.item(KindUnit, 0, "other", 0)
		recMust(t, e.f.db.Create(&dependencyRow{
			ItemID: unit, DependsOn: other, Until: EventLanded, Blocks: StepStart, Reason: "wait",
		}).Error, "creating dependency")
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventStarted, Branch: "feature/x"}
		out := recDecode(t, e.record("architect-a", in))
		if out.Records[0].Item.Status != "In progress" {
			t.Fatalf("status = %q, want In progress", out.Records[0].Item.Status)
		}
	})
	t.Run("ended item", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.event("architect-a", newEvent{Item: unit, Event: EventWithdrawn, Note: "stop"})
		engineer := e.session("engineer-1")
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-1"}
		out := recDecode(t, e.record("architect-a", in))
		if out.Records[0].Item.Status != "Dispatched" {
			t.Fatalf("status = %q, want Dispatched", out.Records[0].Item.Status)
		}
		row := e.itemRow(unit)
		if row.Assignee == nil || *row.Assignee != engineer {
			t.Fatalf("assignee = %v, want engineer-1", row.Assignee)
		}
	})
	t.Run("missing branch and target commit", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1})
		e.f.external.OnTargetFn = func(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
			return false, nil
		}
		start := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventStarted, Branch: "no-such-branch"}
		recDecode(t, e.record("architect-a", start))
		land := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "abcdef1"}
		out := recDecode(t, e.record("architect-a", land))
		if out.Records[0].Item.Status != "Landed" {
			t.Fatalf("status = %q, want Landed", out.Records[0].Item.Status)
		}
	})
	t.Run("external unavailable", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			return external.Commit{}, "", apperr.New(apperr.ExternalUnavailable, "external system unavailable")
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "ABCDEF1"}
		out := recDecode(t, e.record("architect-a", in))
		if len(out.Records) != 1 {
			t.Fatalf("records = %d, want 1", len(out.Records))
		}
		rows := e.events(unit)
		if got := rows[len(rows)-1].Commit; got != "abcdef1" {
			t.Fatalf("commit = %q, want lowercased input", got)
		}
	})
	t.Run("segment commits unavailable", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			return nil, apperr.New(apperr.ExternalUnavailable, "external system unavailable")
		}
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventBoarded,
			Branch: "segment-1", Commit: "abcdef1", Base: "1234567",
		}
		out := recDecode(t, e.record("architect-a", in))
		if out.Records[0].Item.Status != "Boarded" {
			t.Fatalf("status = %q, want Boarded", out.Records[0].Item.Status)
		}
		if segs := e.segments(EventID(out.Records[0].EventID)); len(segs) != 0 {
			t.Fatalf("segment commits = %+v, want none", segs)
		}
	})
}

// TestRecordResolveCommitOutcomes checks exists, missing, unknown and error
// outcomes from ResolveCommit, including the time captured at the call start.
func TestRecordResolveCommitOutcomes(t *testing.T) {
	t.Parallel()

	t.Run("exists uses full lowercase commit and start time", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		callAt := e.f.clock.Now()
		commitAt := time.Unix(1767312000, 0).UTC()
		e.f.external.ResolveCommitFn = func(ctx context.Context, id external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			if id != e.project || sha != "abcdef1" {
				t.Errorf("ResolveCommit(%d, %q), want project %d and lowercased sha", id, sha, e.project)
			}
			e.f.clock.Advance(30 * time.Second)
			return external.Commit{SHA: strings.ToUpper(recFullC1), At: commitAt}, external.CommitExists, nil
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "ABCDEF1"}
		out := recDecode(t, e.record("architect-a", in))
		if !out.Records[0].At.Equal(callAt) {
			t.Fatalf("record at = %v, want call start %v", out.Records[0].At, callAt)
		}
		rows := e.events(unit)
		last := rows[len(rows)-1]
		if last.Commit != recFullC1 {
			t.Fatalf("stored commit = %q, want %q", last.Commit, recFullC1)
		}
		if last.CommitAt == nil || !last.CommitAt.Equal(commitAt) {
			t.Fatalf("stored commit_at = %v, want %v", last.CommitAt, commitAt)
		}
		if !last.At.Equal(callAt) {
			t.Fatalf("event at = %v, want call start %v", last.At, callAt)
		}
		records, err := e.f.svc.Events(e.f.db, unit)
		recMust(t, err, "loading events")
		if len(records) == 0 || !records[len(records)-1].CommitAt.Equal(commitAt) {
			t.Fatalf("EventRecord commit_at = %+v, want %v", records[len(records)-1].CommitAt, commitAt)
		}
		if e.f.external.callCount("ResolveCommit") != 1 {
			t.Fatalf("ResolveCommit calls = %d, want 1", e.f.external.callCount("ResolveCommit"))
		}
	})
	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, nil)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1"}
		recRequireError(t, e.record("architect-a", in), apperr.CommitNotFound)
		recRequireUnchanged(t, e, before)
	})
	t.Run("unknown keeps input", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			return external.Commit{SHA: sha}, external.CommitUnknown, nil
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "ABCDEF1"}
		recDecode(t, e.record("architect-a", in))
		rows := e.events(unit)
		last := rows[len(rows)-1]
		if got := last.Commit; got != "abcdef1" {
			t.Fatalf("commit = %q, want lowercased input", got)
		}
		if last.CommitAt != nil {
			t.Fatalf("commit_at = %v, want empty for unknown commit", last.CommitAt)
		}
	})
	t.Run("exists without commit time leaves commit_at empty", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "ABCDEF1"}
		recDecode(t, e.record("architect-a", in))
		rows := e.events(unit)
		last := rows[len(rows)-1]
		if last.Commit != recFullC1 {
			t.Fatalf("commit = %q, want %q", last.Commit, recFullC1)
		}
		if last.CommitAt != nil {
			t.Fatalf("commit_at = %v, want empty when commit time is unreadable", last.CommitAt)
		}
		records, err := e.f.svc.Events(e.f.db, unit)
		recMust(t, err, "loading events")
		if !records[len(records)-1].CommitAt.IsZero() {
			t.Fatalf("EventRecord commit_at = %v, want zero", records[len(records)-1].CommitAt)
		}
	})
	t.Run("invalid argument passed through", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			return external.Commit{}, "", apperr.New(apperr.InvalidArgument, "malformed commit")
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1"}
		detail := recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		if detail != "malformed commit" {
			t.Fatalf("detail = %q, want external detail unchanged", detail)
		}
		if e.f.external.callCount("SegmentCommits") != 0 {
			t.Fatalf("SegmentCommits called after ResolveCommit rejection")
		}
		recRequireUnchanged(t, e, before)
	})
	t.Run("other error treated as unknown", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			return external.Commit{}, "", apperr.New(apperr.ExternalUnavailable, "unavailable")
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "ABCDEF1"}
		recDecode(t, e.record("architect-a", in))
		rows := e.events(unit)
		last := rows[len(rows)-1]
		if got := last.Commit; got != "abcdef1" {
			t.Fatalf("commit = %q, want lowercased input", got)
		}
		if last.CommitAt != nil {
			t.Fatalf("commit_at = %v, want empty after resolve error", last.CommitAt)
		}
	})
	t.Run("commit time comes from commit not base", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		commitAt := time.Unix(1767312000, 0).UTC()
		baseAt := time.Unix(1767225600, 0).UTC()
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			if sha == "abcdef1" {
				return external.Commit{SHA: recFullC1, At: commitAt}, external.CommitExists, nil
			}
			return external.Commit{SHA: recFullBase, At: baseAt}, external.CommitExists, nil
		}
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			return nil, nil
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "abcdef1", Base: "1234567"}
		recDecode(t, e.record("architect-a", in))
		rows := e.events(unit)
		last := rows[len(rows)-1]
		if last.Commit != recFullC1 || last.Base != recFullBase {
			t.Fatalf("commit/base = %q/%q, want resolved values", last.Commit, last.Base)
		}
		if last.CommitAt == nil || !last.CommitAt.Equal(commitAt) || last.CommitAt.Equal(baseAt) {
			t.Fatalf("commit_at = %v, want commit time %v not base time %v", last.CommitAt, commitAt, baseAt)
		}
	})
	t.Run("base outcomes", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			if sha == "abcdef1" {
				return external.Commit{SHA: recFullC1}, external.CommitExists, nil
			}
			return external.Commit{SHA: sha}, external.CommitUnknown, nil
		}
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			t.Error("SegmentCommits called although base was not resolved")
			return nil, nil
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "abcdef1", Base: "1234567"}
		out := recDecode(t, e.record("architect-a", in))
		rows := e.events(unit)
		last := rows[len(rows)-1]
		if last.Commit != recFullC1 || last.Base != "1234567" {
			t.Fatalf("commit/base = %q/%q, want resolved commit and lowercased base", last.Commit, last.Base)
		}
		if e.f.external.callCount("SegmentCommits") != 0 {
			t.Fatalf("SegmentCommits calls = %d, want 0", e.f.external.callCount("SegmentCommits"))
		}
		if segs := e.segments(EventID(out.Records[0].EventID)); len(segs) != 0 {
			t.Fatalf("segment commits = %+v, want none", segs)
		}
	})
}

// TestRecordResolveCommitPerProject checks one resolution per project and the
// per-project commit stored on each item's event.
func TestRecordResolveCommitPerProject(t *testing.T) {
	t.Parallel()

	t.Run("two projects once each", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		projectB := e.addProject("example/web")
		unitA1 := e.item(KindUnit, 0, "a1", 0)
		unitA2 := e.item(KindUnit, 0, "a2", 0)
		unitB := e.itemIn(projectB, KindUnit, 0, "b", 0)
		atA := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		atB := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
		counts := make(map[external.ProjectID]int)
		var mu sync.Mutex
		e.f.external.ResolveCommitFn = func(_ context.Context, id external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			mu.Lock()
			counts[id]++
			mu.Unlock()
			if id == projectB {
				return external.Commit{SHA: recFullOther, At: atB}, external.CommitExists, nil
			}
			return external.Commit{SHA: recFullC1, At: atA}, external.CommitExists, nil
		}
		in := ledgerRecordInput{
			Items:  []string{fmt.Sprint(unitA1), fmt.Sprint(unitA2), fmt.Sprint(unitB)},
			Event:  EventSubmitted,
			Commit: "abcdef1",
		}
		out := recDecode(t, e.record("architect-a", in))
		if len(out.Records) != 3 {
			t.Fatalf("records = %d, want 3", len(out.Records))
		}
		if counts[e.project] != 1 || counts[projectB] != 1 {
			t.Fatalf("ResolveCommit calls per project = %v, want 1 for each", counts)
		}
		wantA, wantB := recFullC1, recFullOther
		for i, tc := range []struct {
			item ItemID
			want string
			at   time.Time
		}{{unitA1, wantA, atA}, {unitA2, wantA, atA}, {unitB, wantB, atB}} {
			rows := e.events(tc.item)
			last := rows[len(rows)-1]
			if got := last.Commit; got != tc.want {
				t.Errorf("item %d commit = %q, want %q", tc.item, got, tc.want)
			}
			if last.CommitAt == nil || !last.CommitAt.Equal(tc.at) {
				t.Errorf("item %d commit_at = %v, want %v", tc.item, last.CommitAt, tc.at)
			}
			record := reportedLatestByID(t, e.f, tc.item, EventID(out.Records[i].EventID))
			if !record.CommitAt.Equal(tc.at) {
				t.Errorf("item %d EventRecord CommitAt = %v, want %v", tc.item, record.CommitAt, tc.at)
			}
		}
	})
	t.Run("missing project names item index", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		projectB := e.addProject("example/web")
		unitA := e.item(KindUnit, 0, "a", 0)
		unitB := e.itemIn(projectB, KindUnit, 0, "b", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, id external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			if id == projectB {
				return external.Commit{}, external.CommitMissing, nil
			}
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items:  []string{fmt.Sprint(unitA), fmt.Sprint(unitB)},
			Event:  EventSubmitted,
			Commit: "abcdef1",
		}
		detail := recRequireError(t, e.record("architect-a", in), apperr.CommitNotFound)
		if !strings.Contains(detail, "item 2 (items[1])") {
			t.Errorf("detail = %q, want second item named", detail)
		}
		recRequireUnchanged(t, e, before)
	})
}

// TestRecordSegmentCommits checks SegmentCommits arguments and stored commits,
// skipping the call for unresolved commits, and invalid-argument rejection for
// boarded and landed events.
func TestRecordSegmentCommits(t *testing.T) {
	t.Parallel()

	t.Run("boarded stores segment commits", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		e.f.external.SegmentCommitsFn = func(_ context.Context, id external.ProjectID, tip, base string) ([]string, error) {
			if id != e.project || tip != recFullC1 || base != recFullBase {
				t.Errorf("SegmentCommits(%d, %q, %q), want project %d and resolved commits", id, tip, base, e.project)
			}
			return []string{recFullTip, recFullMid}, nil
		}
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventBoarded,
			Branch: "segment-1", Commit: "abcdef1", Base: "1234567",
		}
		out := recDecode(t, e.record("architect-a", in))
		if out.Records[0].Item.Status != "Boarded" {
			t.Fatalf("status = %q, want Boarded", out.Records[0].Item.Status)
		}
		segs := e.segments(EventID(out.Records[0].EventID))
		if len(segs) != 2 || segs[0].Commit != recFullTip || segs[1].Commit != recFullMid {
			t.Fatalf("segment commits = %+v, want %s and %s", segs, recFullTip, recFullMid)
		}
		rows := e.events(unit)
		last := rows[len(rows)-1]
		if last.BoardMet == nil || !*last.BoardMet {
			t.Fatalf("board_met = %v, want true", last.BoardMet)
		}
		if last.Commit != recFullC1 || last.Base != recFullBase || last.Branch != "segment-1" {
			t.Fatalf("boarded event = %+v", last)
		}
	})
	t.Run("landed with base stores segment commits", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _ string, _ string) ([]string, error) {
			return []string{recFullTip, recFullMid}, nil
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "abcdef1", Base: "1234567"}
		out := recDecode(t, e.record("architect-a", in))
		if len(e.segments(EventID(out.Records[0].EventID))) != 2 {
			t.Fatalf("segment commits = %+v, want 2", e.segments(EventID(out.Records[0].EventID)))
		}
	})
	t.Run("landed without base does not compute", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1})
		e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			t.Errorf("SegmentCommits called without base")
			return nil, nil
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "abcdef1"}
		out := recDecode(t, e.record("architect-a", in))
		if len(e.segments(EventID(out.Records[0].EventID))) != 0 {
			t.Fatalf("segment commits = %+v, want none", e.segments(EventID(out.Records[0].EventID)))
		}
	})
	t.Run("unresolved commit or base skips segment commits", func(t *testing.T) {
		t.Parallel()
		outcomes := []struct {
			name  string
			state external.CommitState
			err   error
		}{
			{name: "unknown", state: external.CommitUnknown},
			{name: "error", err: apperr.New(apperr.ExternalUnavailable, "external system unavailable")},
		}
		for _, event := range []Event{EventBoarded, EventLanded} {
			for _, field := range []string{"commit", "base"} {
				for _, outcome := range outcomes {
					t.Run(string(event)+"/"+field+"/"+outcome.name, func(t *testing.T) {
						t.Parallel()
						e := newRecEnv(t)
						unit := e.item(KindUnit, 0, "unit", 0)
						target := "abcdef1"
						if field == "base" {
							target = "1234567"
						}
						e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
							if sha == target {
								return external.Commit{SHA: sha}, outcome.state, outcome.err
							}
							if sha == "abcdef1" {
								return external.Commit{SHA: recFullC1}, external.CommitExists, nil
							}
							if sha == "1234567" {
								return external.Commit{SHA: recFullBase}, external.CommitExists, nil
							}
							return external.Commit{}, external.CommitMissing, nil
						}
						e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
							t.Error("SegmentCommits called for an unresolved commit or base")
							return nil, nil
						}
						in := ledgerRecordInput{
							Items: []string{fmt.Sprint(unit)}, Event: event,
							Commit: "abcdef1", Base: "1234567",
						}
						if event == EventBoarded {
							in.Branch = "segment-1"
						}
						out := recDecode(t, e.record("architect-a", in))
						if e.f.external.callCount("SegmentCommits") != 0 {
							t.Fatalf("SegmentCommits calls = %d, want 0", e.f.external.callCount("SegmentCommits"))
						}
						if segs := e.segments(EventID(out.Records[0].EventID)); len(segs) != 0 {
							t.Fatalf("segment commits = %+v, want none", segs)
						}
						last := e.events(unit)
						row := last[len(last)-1]
						wantCommit, wantBase := recFullC1, recFullBase
						if field == "commit" {
							wantCommit = target
						} else {
							wantBase = target
						}
						if row.Commit != wantCommit || row.Base != wantBase {
							t.Fatalf("commit/base = %q/%q, want %q/%q", row.Commit, row.Base, wantCommit, wantBase)
						}
					})
				}
			}
		}
	})
	t.Run("invalid argument rejects boarding and landing", func(t *testing.T) {
		t.Parallel()
		for _, event := range []Event{EventBoarded, EventLanded} {
			e := newRecEnv(t)
			unit := e.item(KindUnit, 0, "unit", 0)
			recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
			e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
				return nil, apperr.New(apperr.InvalidArgument, "base is not an ancestor of commit")
			}
			before := dbtest.Dump(t, e.f.db)
			in := ledgerRecordInput{
				Items: []string{fmt.Sprint(unit)}, Event: event,
				Commit: "abcdef1", Base: "1234567",
			}
			if event == EventBoarded {
				in.Branch = "segment-1"
			}
			detail := recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
			if detail != "base is not an ancestor of commit" {
				t.Errorf("event %s detail = %q, want external detail unchanged", event, detail)
			}
			recRequireUnchanged(t, e, before)
		}
	})
}

// TestRecordMetrics checks custom metrics, their validation and that a
// duplicate record does not write them again.
func TestRecordMetrics(t *testing.T) {
	t.Parallel()

	t.Run("submitted with tokens", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1})
		e.f.clock.Advance(5 * time.Second)
		at := e.f.clock.Now()
		in := ledgerRecordInput{
			Items:   []string{fmt.Sprint(unit)},
			Event:   EventSubmitted,
			Commit:  "abcdef1",
			Metrics: []ledgerRecordMetric{recMetric("tokens", 1234), recMetric("retries-1", 0)},
		}
		out := recDecode(t, e.record("architect-a", in))
		eventID := EventID(out.Records[0].EventID)
		rows := e.metrics(unit)
		byName := make(map[string]metricRow, len(rows))
		for _, row := range rows {
			byName[row.Name] = row
		}
		for name, value := range map[string]float64{"tokens": 1234, "retries-1": 0} {
			row, ok := byName[name]
			if !ok {
				t.Fatalf("metric %q not recorded in %+v", name, rows)
			}
			if row.Value != value {
				t.Errorf("metric %q value = %v, want %v", name, row.Value, value)
			}
			if row.EventID == nil || *row.EventID != eventID {
				t.Errorf("metric %q event_id = %v, want %d", name, row.EventID, eventID)
			}
			if row.ItemID == nil || *row.ItemID != unit || row.ProjectID != e.project {
				t.Errorf("metric %q scope = {item:%v project:%d}", name, row.ItemID, row.ProjectID)
			}
			if !row.At.Equal(at) {
				t.Errorf("metric %q at = %v, want %v", name, row.At, at)
			}
		}
	})
	t.Run("invalid names duplicates and values", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name    string
			metrics []ledgerRecordMetric
		}{
			{"empty name", []ledgerRecordMetric{recMetric("", 1)}},
			{"uppercase", []ledgerRecordMetric{recMetric("Tokens", 1)}},
			{"underscore", []ledgerRecordMetric{recMetric("a_b", 1)}},
			{"dot", []ledgerRecordMetric{recMetric("a.b", 1)}},
			{"space", []ledgerRecordMetric{recMetric("a b", 1)}},
			{"target-ci", []ledgerRecordMetric{recMetric("target-ci", 1)}},
			{"duplicate", []ledgerRecordMetric{recMetric("tokens", 1), recMetric("tokens", 2)}},
			{"negative", []ledgerRecordMetric{recMetric("tokens", -1)}},
			{"missing value", []ledgerRecordMetric{{Name: "tokens"}}},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				e := newRecEnv(t)
				unit := e.item(KindUnit, 0, "unit", 0)
				before := dbtest.Dump(t, e.f.db)
				in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventCompleted, Metrics: tc.metrics}
				recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
				recRequireUnchanged(t, e, before)
			})
		}
	})
	t.Run("duplicate does not write metrics", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1})
		first := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1",
			Metrics: []ledgerRecordMetric{recMetric("tokens", 5)},
		}
		out1 := recDecode(t, e.record("architect-a", first))
		second := first
		second.Metrics = []ledgerRecordMetric{recMetric("tokens", 9)}
		out2 := recDecode(t, e.record("architect-a", second))
		if !out2.Records[0].Duplicate || out2.Records[0].EventID != out1.Records[0].EventID {
			t.Fatalf("second record = %+v, want duplicate of %d", out2.Records[0], out1.Records[0].EventID)
		}
		rows := e.metrics(unit)
		count := 0
		for _, row := range rows {
			if row.Name == "tokens" {
				count++
				if row.Value != 5 {
					t.Errorf("tokens value = %v, want 5", row.Value)
				}
			}
		}
		if count != 1 {
			t.Fatalf("tokens metrics = %d, want 1", count)
		}
	})
	t.Run("metrics with several items rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		u1 := e.item(KindUnit, 0, "u1", 0)
		u2 := e.item(KindUnit, 0, "u2", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(u1), fmt.Sprint(u2)}, Event: EventCompleted,
			Metrics: []ledgerRecordMetric{recMetric("tokens", 1)},
		}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		recRequireUnchanged(t, e, before)
	})
}

// TestRecordSingleItemRulesAndDedupe checks the single-item constraint and that
// several references to one item count once.
func TestRecordSingleItemRulesAndDedupe(t *testing.T) {
	t.Parallel()

	t.Run("before and metrics with several items rejected", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		u1 := e.item(KindUnit, 0, "u1", 0)
		u2 := e.item(KindUnit, 0, "u2", 0)
		first := e.event("architect-a", newEvent{Item: u1, Event: EventReplanned, Note: "x"})
		for name, in := range map[string]ledgerRecordInput{
			"before": {Items: []string{fmt.Sprint(u1), fmt.Sprint(u2)}, Event: EventCompleted, Before: recBefore(first)},
			"metrics": {
				Items: []string{fmt.Sprint(u1), fmt.Sprint(u2)}, Event: EventCompleted,
				Metrics: []ledgerRecordMetric{recMetric("tokens", 1)},
			},
		} {
			t.Run(name, func(t *testing.T) {
				before := dbtest.Dump(t, e.f.db)
				recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
				recRequireUnchanged(t, e, before)
			})
		}
	})
	t.Run("same item by two forms counts once", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 41)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit), "#41"}, Event: EventStarted, Branch: "feature/x",
			Metrics: []ledgerRecordMetric{recMetric("tokens", 7)},
		}
		out := recDecode(t, e.record("architect-a", in))
		if len(out.Records) != 1 || out.Records[0].Item.ID != int64(unit) {
			t.Fatalf("records = %+v, want one record for item %d", out.Records, unit)
		}
		if out.Records[0].Item.Issue == nil || *out.Records[0].Item.Issue != "example/app#41" {
			t.Fatalf("issue = %v, want example/app#41", out.Records[0].Item.Issue)
		}
		tokens := 0
		for _, row := range e.metrics(unit) {
			if row.Name == "tokens" {
				tokens++
				if row.Value != 7 || row.EventID == nil {
					t.Errorf("tokens metric = %+v", row)
				}
			}
		}
		if tokens != 1 {
			t.Fatalf("tokens metrics = %d, want 1", tokens)
		}
	})
	t.Run("same item by two forms with before", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 42)
		dispatched := e.event("architect-a", newEvent{Item: unit, Event: EventDispatched, Assignee: e.session("engineer-1")})
		in := ledgerRecordInput{
			Items: []string{"#42", fmt.Sprint(unit)}, Event: EventStarted, Branch: "feature/x", Before: recBefore(dispatched),
		}
		out := recDecode(t, e.record("architect-a", in))
		if len(out.Records) != 1 || out.Records[0].Duplicate {
			t.Fatalf("records = %+v, want one new record", out.Records)
		}
		rows := e.events(unit)
		if len(rows) != 3 || rows[1].Event != EventStarted || !rows[1].Backfilled || rows[2].Event != EventDispatched {
			t.Fatalf("events = %+v, want created, backfilled started, dispatched", rows)
		}
	})
	t.Run("order and duplicate removal", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		u1 := e.item(KindUnit, 0, "u1", 51)
		u2 := e.item(KindUnit, 0, "u2", 52)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(u2), "#51", fmt.Sprint(u1), fmt.Sprint(u2)},
			Event: EventStarted, Branch: "feature/x",
		}
		out := recDecode(t, e.record("architect-a", in))
		if len(out.Records) != 2 || out.Records[0].Item.ID != int64(u2) || out.Records[1].Item.ID != int64(u1) {
			t.Fatalf("records = %+v, want u2 then u1", out.Records)
		}
		if out.Records[0].Item.Issue == nil || *out.Records[0].Item.Issue != "example/app#52" {
			t.Errorf("first issue = %v, want example/app#52", out.Records[0].Item.Issue)
		}
		if out.Records[1].Item.Issue == nil || *out.Records[1].Item.Issue != "example/app#51" {
			t.Errorf("second issue = %v, want example/app#51", out.Records[0].Item.Issue)
		}
	})
}

// TestRecordValidationOrder checks the order in which record validation
// reports the first error.
func TestRecordValidationOrder(t *testing.T) {
	t.Parallel()

	t.Run("session before arguments", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		before := dbtest.Dump(t, e.f.db)
		res := e.f.call(t, "", "record", ledgerRecordInput{})
		recRequireError(t, res, apperr.NoSessionKey)
		res = e.f.call(t, "ghost", "record", ledgerRecordInput{})
		recRequireError(t, res, apperr.NotRegistered)
		recRequireUnchanged(t, e, before)
	})
	t.Run("event shape before items", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{"99999"}}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		recRequireUnchanged(t, e, before)
	})
	t.Run("items before event applicability", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit), "99999"},
			Event: EventSubmitted, Note: "x",
		}
		detail := recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		if !strings.Contains(detail, "item 2 (items[1])") {
			t.Errorf("detail = %q, want second item named", detail)
		}
		recRequireUnchanged(t, e, before)
	})
	t.Run("applicability before assignee", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		task := e.item(KindTask, 0, "task", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(task)}, Event: EventDispatched, Assignee: "ghost",
		}
		recRequireError(t, e.record("architect-a", in), apperr.EventNotApplicable)
		recRequireUnchanged(t, e, before)
	})
	t.Run("assignee before before", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "ghost", Before: recBefore(99999),
		}
		recRequireError(t, e.record("architect-a", in), apperr.UnknownSession)
		recRequireUnchanged(t, e, before)
	})
	t.Run("before before commit format", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "xyz", Before: recBefore(99999),
		}
		recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		if e.f.external.callCount("ResolveCommit") != 0 {
			t.Fatalf("ResolveCommit called before rejecting before")
		}
		recRequireUnchanged(t, e, before)
	})
	t.Run("commit format", func(t *testing.T) {
		t.Parallel()
		for _, value := range []string{"xyz", "123456", strings.Repeat("a", 65), "abcdefg", "abc def1"} {
			e := newRecEnv(t)
			unit := e.item(KindUnit, 0, "unit", 0)
			before := dbtest.Dump(t, e.f.db)
			in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: value}
			recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
			if e.f.external.callCount("ResolveCommit") != 0 {
				t.Errorf("ResolveCommit called for malformed commit %q", value)
			}
			recRequireUnchanged(t, e, before)
		}
	})
	t.Run("items before commit format", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{Items: []string{"99999"}, Event: EventSubmitted, Commit: "xyz"}
		recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		recRequireUnchanged(t, e, before)
	})
}

// TestRecordBeforeZeroAndNull checks that an explicit before of 0 is refused
// while an omitted or null before records an ordinary event.
func TestRecordBeforeZeroAndNull(t *testing.T) {
	t.Parallel()

	t.Run("omitted and null record ordinary events", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body string
		}{
			{name: "omitted", body: `{"items":["%d"],"event":"started"}`},
			{name: "null", body: `{"items":["%d"],"event":"started","before":null}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				e := newRecEnv(t)
				unit := e.item(KindUnit, 0, "unit", 0)
				body := json.RawMessage(fmt.Sprintf(tc.body, unit))
				out := recDecode(t, e.recordRaw("architect-a", body))
				if len(out.Records) != 1 || out.Records[0].Duplicate {
					t.Fatalf("records = %+v, want one new record", out.Records)
				}
				rows := e.events(unit)
				if len(rows) != 2 || rows[1].Event != EventStarted || rows[1].Backfilled {
					t.Fatalf("events = %+v, want created and a non-backfilled started", rows)
				}
			})
		}
	})
	t.Run("explicit zero is not found", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		before := dbtest.Dump(t, e.f.db)
		res := e.recordRaw("architect-a", json.RawMessage(fmt.Sprintf(`{"items":["%d"],"event":"started","before":0}`, unit)))
		recRequireError(t, res, apperr.NotFound)
		recRequireUnchanged(t, e, before)
	})
}

// TestRecordBatchAtomic checks that an invalid item late in a batch leaves
// nothing from earlier items in the same call.
func TestRecordBatchAtomic(t *testing.T) {
	t.Parallel()

	t.Run("invalid event for last item", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		task := e.item(KindTask, 0, "task", 0)
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit), fmt.Sprint(task)},
			Event: EventSubmitted, Note: "x",
		}
		recRequireError(t, e.record("architect-a", in), apperr.EventNotApplicable)
		recRequireUnchanged(t, e, before)
	})
	t.Run("missing commit for last project", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		projectB := e.addProject("example/web")
		unitA := e.item(KindUnit, 0, "a", 0)
		unitB := e.itemIn(projectB, KindUnit, 0, "b", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, id external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			if id == projectB {
				return external.Commit{}, external.CommitMissing, nil
			}
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		before := dbtest.Dump(t, e.f.db)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unitA), fmt.Sprint(unitB)},
			Event: EventSubmitted, Commit: "abcdef1",
		}
		recRequireError(t, e.record("architect-a", in), apperr.CommitNotFound)
		recRequireUnchanged(t, e, before)
		if rows := e.events(unitA); len(rows) != 1 {
			t.Fatalf("unit A events = %+v, want only created", rows)
		}
	})
}

// TestRecordRequirement012AtAndRecorder checks that the service fills time and
// recorder and rejects attempts to specify them.
func TestRecordRequirement012AtAndRecorder(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	engineer := e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	e.f.clock.Advance(90 * time.Second)
	at := e.f.clock.Now()
	in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventStarted, Branch: "feature/x"}
	out := recDecode(t, e.record("engineer-1", in))
	if !out.Records[0].At.Equal(at) {
		t.Fatalf("record at = %v, want %v", out.Records[0].At, at)
	}
	rows := e.events(unit)
	last := rows[len(rows)-1]
	if last.By == nil || *last.By != engineer || !last.At.Equal(at) {
		t.Fatalf("event by/at = %v/%v, want %d/%v", last.By, last.At, engineer, at)
	}

	for name, body := range map[string]string{
		"at": fmt.Sprintf(`{"items":[%q],"event":"completed","at":"2026-01-01T00:00:00Z"}`, fmt.Sprint(unit)),
		"by": fmt.Sprintf(`{"items":[%q],"event":"completed","by":"engineer-2"}`, fmt.Sprint(unit)),
	} {
		t.Run(name, func(t *testing.T) {
			before := dbtest.Dump(t, e.f.db)
			res := e.recordRaw("engineer-1", json.RawMessage(body))
			recRequireError(t, res, apperr.InvalidArgument)
			recRequireUnchanged(t, e, before)
		})
	}
	t.Run("nested metric field", func(t *testing.T) {
		before := dbtest.Dump(t, e.f.db)
		body := fmt.Sprintf(`{"items":[%q],"event":"completed","metrics":[{"name":"tokens","value":1,"extra":1}]}`, fmt.Sprint(unit))
		res := e.recordRaw("engineer-1", json.RawMessage(body))
		recRequireError(t, res, apperr.InvalidArgument)
		recRequireUnchanged(t, e, before)
	})
}

// TestRecordRequirement005Dispatch checks REQ-ledger-005 acceptance.
func TestRecordRequirement005Dispatch(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	engineer1 := e.session("engineer-1")
	engineer2 := e.session("engineer-2")
	unit := e.item(KindUnit, 0, "unit", 0)

	first := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-1"}
	recDecode(t, e.record("architect-a", first))
	if row := e.itemRow(unit); row.Assignee == nil || *row.Assignee != engineer1 {
		t.Fatalf("assignee = %v, want engineer-1 (%d)", row.Assignee, engineer1)
	}
	second := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-2"}
	recDecode(t, e.record("architect-a", second))
	if row := e.itemRow(unit); row.Assignee == nil || *row.Assignee != engineer2 {
		t.Fatalf("assignee = %v, want engineer-2 (%d)", row.Assignee, engineer2)
	}
}

// TestRecordRequirement011MultipleItems checks REQ-ledger-011 acceptance and
// that a task and its units ending together add no children-ended change.
func TestRecordRequirement011MultipleItems(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	architect := e.session("architect-a")
	task := e.item(KindTask, 0, "task", 0)
	units := make([]ItemID, 3)
	for i := range units {
		units[i] = e.item(KindUnit, task, fmt.Sprintf("unit %d", i+1), 0)
	}
	base := e.lastSeq()
	items := []string{fmt.Sprint(task), fmt.Sprint(units[0]), fmt.Sprint(units[1]), fmt.Sprint(units[2])}
	in := ledgerRecordInput{Items: items, Event: EventWithdrawn, Note: "stop work"}
	out := recDecode(t, e.record("architect-a", in))
	if len(out.Records) != 4 {
		t.Fatalf("records = %d, want 4", len(out.Records))
	}
	for i, rec := range out.Records {
		want := ItemID(0)
		if i == 0 {
			want = task
		} else {
			want = units[i-1]
		}
		if rec.Item.ID != int64(want) || rec.Item.Status != "Withdrawn" || rec.Duplicate {
			t.Errorf("record %d = %+v, want item %d withdrawn", i, rec, want)
		}
		rows := e.events(want)
		last := rows[len(rows)-1]
		if last.Note != "stop work" || last.By == nil || *last.By != architect {
			t.Errorf("item %d event = %+v", want, last)
		}
	}
	changes := e.changes(base)
	if len(changes) != 4 {
		t.Fatalf("changes = %d, want 4 event changes: %+v", len(changes), changes)
	}
	for i, change := range changes {
		if change.Kind != ChangeEvent || change.ItemID == nil || *change.ItemID != ItemID(out.Records[i].Item.ID) {
			t.Errorf("change %d = %+v, want event for item %d", i, change, out.Records[i].Item.ID)
		}
	}
}

// TestRecordRequirement030Durations examines the PRD times for recorded
// durations.
func TestRecordRequirement030Durations(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	recResolveTable(e, map[string]string{"abcdef1": recFullC1})

	start := e.f.clock.Now()
	target := time.Date(start.Year(), start.Month(), start.Day(), 10, 0, 0, 0, time.UTC)
	e.f.clock.Advance(target.Sub(start))
	// Created event at 10:00, dispatch at 10:02.
	e.f.clock.Advance(2 * time.Minute)
	dispatch := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-1"}
	recDecode(t, e.record("architect-a", dispatch))
	e.f.clock.Advance(3 * time.Minute)
	startWork := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventStarted, Branch: "feature/x"}
	recDecode(t, e.record("engineer-1", startWork))
	e.f.clock.Advance(85 * time.Minute)
	submit := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1"}
	recDecode(t, e.record("engineer-1", submit))
	e.f.clock.Advance(20 * time.Minute)
	returned := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventReturned, Note: "fix"}
	recDecode(t, e.record("architect-a", returned))

	wantTimes := map[string]time.Time{
		"10:05": time.Date(start.Year(), start.Month(), start.Day(), 10, 5, 0, 0, time.UTC),
		"11:30": time.Date(start.Year(), start.Month(), start.Day(), 11, 30, 0, 0, time.UTC),
		"11:50": time.Date(start.Year(), start.Month(), start.Day(), 11, 50, 0, 0, time.UTC),
	}
	want := map[string]float64{
		"dispatched..started": 180,
		"started..submitted":  5100,
		"submitted..returned": 1200,
	}
	got := make(map[string]metricRow)
	for _, row := range e.metrics(unit) {
		got[row.Name] = row
	}
	for name, value := range want {
		row, ok := got[name]
		if !ok {
			t.Errorf("missing duration metric %q in %+v", name, e.metrics(unit))
			continue
		}
		if row.Value != value {
			t.Errorf("metric %q = %v, want %v", name, row.Value, value)
		}
		if row.EventID != nil {
			t.Errorf("duration metric %q has event_id %v, want nil", name, *row.EventID)
		}
	}
	if row := got["dispatched..started"]; !row.At.UTC().Equal(wantTimes["10:05"]) {
		t.Errorf("dispatched..started at = %v, want 10:05", row.At)
	}
	if row := got["started..submitted"]; !row.At.UTC().Equal(wantTimes["11:30"]) {
		t.Errorf("started..submitted at = %v, want 11:30", row.At)
	}
	if row := got["submitted..returned"]; !row.At.UTC().Equal(wantTimes["11:50"]) {
		t.Errorf("submitted..returned at = %v, want 11:50", row.At)
	}
}

// TestRecordRequirement034SessionLanded checks that a session can record a
// landing unknown to the service.
func TestRecordRequirement034SessionLanded(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	engineer := e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	recResolveTable(e, map[string]string{"abcdef1": recFullC1})
	in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "abcdef1"}
	out := recDecode(t, e.record("engineer-1", in))
	if out.Records[0].Item.Status != "Landed" {
		t.Fatalf("status = %q, want Landed", out.Records[0].Item.Status)
	}
	rows := e.events(unit)
	last := rows[len(rows)-1]
	if last.Event != EventLanded || last.Commit != recFullC1 || last.By == nil || *last.By != engineer {
		t.Fatalf("landed event = %+v, want landed by engineer-1 with full commit", last)
	}
}

// TestRecordBackfillRequirement016And017 checks backfilled ordering, status,
// changed data and that no duration is computed from a backfilled event.
func TestRecordBackfillRequirement016And017(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	engineer := e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	dispatched := e.event("architect-a", newEvent{Item: unit, Event: EventDispatched, Assignee: engineer})
	e.event("engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/x"})
	e.event("engineer-1", newEvent{Item: unit, Event: EventSubmitted, Commit: recFullC1})
	e.event("architect-a", newEvent{Item: unit, Event: EventReturned, Note: "fix"})
	e.event("engineer-1", newEvent{Item: unit, Event: EventStarted, Branch: "feature/x"})
	approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Commit: recFullC2})
	metricsBefore := len(e.metrics(unit))
	baseSeq := e.lastSeq()

	e.f.clock.Advance(3 * time.Minute)
	at := e.f.clock.Now()
	recResolveTable(e, map[string]string{"c2c2c2c": recFullC2})
	in := ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "c2c2c2c", Before: recBefore(approved),
	}
	out := recDecode(t, e.record("engineer-1", in))
	if len(out.Records) != 1 || out.Records[0].Duplicate || out.Records[0].Event != EventSubmitted {
		t.Fatalf("records = %+v, want one new submitted event", out.Records)
	}
	if out.Records[0].Item.Status != "Approved" {
		t.Fatalf("status = %q, want Approved", out.Records[0].Item.Status)
	}
	if !out.Records[0].At.Equal(at) {
		t.Fatalf("record at = %v, want %v", out.Records[0].At, at)
	}
	rows := e.events(unit)
	if len(rows) != 8 {
		t.Fatalf("event count = %d, want 8", len(rows))
	}
	backfilled := rows[6]
	if backfilled.Event != EventSubmitted || !backfilled.Backfilled || backfilled.Commit != recFullC2 {
		t.Fatalf("backfilled event = %+v, want submitted c2 backfilled", backfilled)
	}
	if rows[7].ID != approved || rows[7].Position != backfilled.Position+1 {
		t.Fatalf("approved event = %+v, want after backfilled at position %d", rows[7], backfilled.Position+1)
	}
	if backfilled.StartMet != nil || backfilled.BoardMet != nil || backfilled.ChildrenEnded != nil {
		t.Fatalf("backfilled event conditions = %v/%v/%v, want all nil", backfilled.StartMet, backfilled.BoardMet, backfilled.ChildrenEnded)
	}
	if got := len(e.metrics(unit)); got != metricsBefore {
		t.Fatalf("metrics count after backfill = %d, want %d", got, metricsBefore)
	}
	changes := e.changes(baseSeq)
	if len(changes) != 1 || changes[0].Kind != ChangeEvent || changes[0].Ref == nil || *changes[0].Ref != int64(backfilled.ID) {
		t.Fatalf("changes = %+v, want one event change for %d", changes, backfilled.ID)
	}
	var data EventData
	recMust(t, json.Unmarshal([]byte(changes[0].Data), &data), "decoding change data")
	if data.Event != EventSubmitted || !data.Backfilled {
		t.Fatalf("change data = %+v, want submitted and backfilled", data)
	}
	if dispatched == 0 {
		t.Fatal("dispatch event was not recorded")
	}
}

// TestRecordBackfillStatusAndSameBefore checks backfill status changes when no
// later status event exists, ordering of two backfills before the same event.
func TestRecordBackfillStatusAndSameBefore(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	engineer := e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	e.event("architect-a", newEvent{Item: unit, Event: EventDispatched, Assignee: engineer})
	replanned := e.event("architect-a", newEvent{Item: unit, Event: EventReplanned, Note: "later"})

	startIn := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventStarted, Branch: "feature/x", Before: recBefore(replanned)}
	startOut := recDecode(t, e.record("engineer-1", startIn))
	if startOut.Records[0].Item.Status != "In progress" {
		t.Fatalf("status after backfilled start = %q, want In progress", startOut.Records[0].Item.Status)
	}

	unit2 := e.item(KindUnit, 0, "unit2", 0)
	approved2 := e.event("architect-a", newEvent{Item: unit2, Event: EventApproved, Commit: recFullC2})
	recResolveTable(e, map[string]string{"c1c1c1c": recFullC1})
	first := ledgerRecordInput{Items: []string{fmt.Sprint(unit2)}, Event: EventSubmitted, Commit: "c1c1c1c", Before: recBefore(approved2)}
	firstOut := recDecode(t, e.record("engineer-1", first))
	second := ledgerRecordInput{Items: []string{fmt.Sprint(unit2)}, Event: EventReturned, Note: "fix", Before: recBefore(approved2)}
	secondOut := recDecode(t, e.record("architect-a", second))
	rows := e.events(unit2)
	if len(rows) != 4 {
		t.Fatalf("unit2 event count = %d, want 4", len(rows))
	}
	if rows[1].ID != EventID(firstOut.Records[0].EventID) || rows[2].ID != EventID(secondOut.Records[0].EventID) || rows[3].ID != approved2 {
		t.Fatalf("order = [%d, %d, %d, %d], want created, first, second, approved",
			rows[0].ID, rows[1].ID, rows[2].ID, rows[3].ID)
	}
}

// TestRecordDuplicateThroughTool checks every duplicate rule through the tool.
func TestRecordDuplicateThroughTool(t *testing.T) {
	t.Parallel()

	t.Run("redispatch cycle", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("engineer-1")
		e.session("engineer-2")
		unit := e.item(KindUnit, 0, "unit", 0)
		dispatch := func(name string) toolResult {
			in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: name}
			return e.record("architect-a", in)
		}
		out1 := recDecode(t, dispatch("engineer-1"))
		recDecode(t, dispatch("engineer-2"))
		out3 := recDecode(t, dispatch("engineer-1"))
		if out3.Records[0].Duplicate || out3.Records[0].EventID == out1.Records[0].EventID {
			t.Fatalf("third dispatch = %+v, want new event distinct from %d", out3.Records[0], out1.Records[0].EventID)
		}
		retry := recDecode(t, dispatch("engineer-1"))
		if !retry.Records[0].Duplicate || retry.Records[0].EventID != out3.Records[0].EventID {
			t.Fatalf("retry third dispatch = %+v, want duplicate %d", retry.Records[0], out3.Records[0].EventID)
		}
		again := recDecode(t, dispatch("engineer-2"))
		if again.Records[0].Duplicate {
			t.Fatalf("dispatch to engineer-2 after third dispatch = %+v, want new event", again.Records[0])
		}
		if got := len(e.events(unit)); got != 5 {
			t.Fatalf("event count = %d, want created plus four dispatches", got)
		}
	})
	t.Run("crosses service landing", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		engineer := e.session("engineer-1")
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventBoarded,
			Branch: "segment-1", Commit: "abcdef1", Base: "1234567",
		}
		boarded := recDecode(t, e.record("engineer-1", in))
		e.f.clock.Advance(time.Minute)
		e.f.event(e.t, "", newEvent{Item: unit, Event: EventLanded, Commit: recFullC1})
		e.f.clock.Advance(time.Minute)
		retry := recDecode(t, e.record("engineer-1", in))
		if !retry.Records[0].Duplicate || retry.Records[0].EventID != boarded.Records[0].EventID {
			t.Fatalf("retry boarded = %+v, want duplicate %d", retry.Records[0], boarded.Records[0].EventID)
		}
		if retry.Records[0].Item.Status != "Landed" {
			t.Fatalf("status after retry = %q, want Landed", retry.Records[0].Item.Status)
		}
		if !retry.Records[0].At.Equal(boarded.Records[0].At) {
			t.Fatalf("retry at = %v, want original %v", retry.Records[0].At, boarded.Records[0].At)
		}
		rows := e.events(unit)
		boardedCount := 0
		for _, row := range rows {
			if row.Event == EventBoarded {
				boardedCount++
			}
		}
		if boardedCount != 1 {
			t.Fatalf("boarded events = %d, want 1", boardedCount)
		}
		if engineer == 0 {
			t.Fatal("engineer session missing")
		}
	})
	t.Run("resubmit after return", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("engineer-1")
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1})
		submit := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1"}
		first := recDecode(t, e.record("engineer-1", submit))
		recDecode(t, e.record("architect-a", ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventReturned, Note: "fix"}))
		second := recDecode(t, e.record("engineer-1", submit))
		if second.Records[0].Duplicate || second.Records[0].EventID == first.Records[0].EventID {
			t.Fatalf("resubmit = %+v, want new event distinct from %d", second.Records[0], first.Records[0].EventID)
		}
		submitted := 0
		for _, row := range e.events(unit) {
			if row.Event == EventSubmitted {
				submitted++
			}
		}
		if submitted != 2 {
			t.Fatalf("submitted events = %d, want 2", submitted)
		}
	})
	t.Run("record again after delete", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		engineer := e.session("engineer-1")
		unit := e.item(KindUnit, 0, "unit", 0)
		dispatch := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-1"}
		first := recDecode(t, e.record("architect-a", dispatch))
		e.deleteEvent(EventID(first.Records[0].EventID), e.session("architect-a"), "wrong assignee")
		second := recDecode(t, e.record("architect-a", dispatch))
		if second.Records[0].Duplicate || second.Records[0].EventID == first.Records[0].EventID {
			t.Fatalf("dispatch after delete = %+v, want new event distinct from %d", second.Records[0], first.Records[0].EventID)
		}
		row := e.itemRow(unit)
		if row.Assignee == nil || *row.Assignee != engineer {
			t.Fatalf("assignee = %v, want engineer-1", row.Assignee)
		}
	})
	t.Run("backfilled duplicate", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("engineer-1")
		unit := e.item(KindUnit, 0, "unit", 0)
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Commit: recFullC2})
		recResolveTable(e, map[string]string{"c2c2c2c": recFullC2})
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "c2c2c2c", Before: recBefore(approved),
		}
		first := recDecode(t, e.record("engineer-1", in))
		retry := recDecode(t, e.record("engineer-1", in))
		if !retry.Records[0].Duplicate || retry.Records[0].EventID != first.Records[0].EventID {
			t.Fatalf("retry backfill = %+v, want duplicate %d", retry.Records[0], first.Records[0].EventID)
		}
		count := 0
		for _, row := range e.events(unit) {
			if row.Event == EventSubmitted {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("backfilled submitted events = %d, want 1", count)
		}
	})
	t.Run("abbreviated commit matches across unknown", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("engineer-1")
		unit := e.item(KindUnit, 0, "unit", 0)
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
			return external.Commit{SHA: sha}, external.CommitUnknown, nil
		}
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "ABCDEF1"}
		first := recDecode(t, e.record("engineer-1", in))
		full := "abcdef1" + strings.Repeat("0", 33)
		recResolveTable(e, map[string]string{"abcdef1": full})
		retry := recDecode(t, e.record("engineer-1", in))
		if !retry.Records[0].Duplicate || retry.Records[0].EventID != first.Records[0].EventID {
			t.Fatalf("retry after resolution = %+v, want duplicate %d", retry.Records[0], first.Records[0].EventID)
		}
		count := 0
		for _, row := range e.events(unit) {
			if row.Event == EventSubmitted {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("submitted events = %d, want 1", count)
		}
	})
	t.Run("empty commits match", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("engineer-1")
		unit := e.item(KindUnit, 0, "unit", 0)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Note: "no commit"}
		first := recDecode(t, e.record("engineer-1", in))
		retry := recDecode(t, e.record("engineer-1", in))
		if !retry.Records[0].Duplicate || retry.Records[0].EventID != first.Records[0].EventID {
			t.Fatalf("retry note-only submit = %+v, want duplicate %d", retry.Records[0], first.Records[0].EventID)
		}
	})
	t.Run("mixed duplicate and new items", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("engineer-1")
		u1 := e.item(KindUnit, 0, "u1", 0)
		u2 := e.item(KindUnit, 0, "u2", 0)
		in1 := ledgerRecordInput{Items: []string{fmt.Sprint(u1)}, Event: EventDispatched, Assignee: "engineer-1"}
		first := recDecode(t, e.record("architect-a", in1))
		inBoth := ledgerRecordInput{Items: []string{fmt.Sprint(u1), fmt.Sprint(u2)}, Event: EventDispatched, Assignee: "engineer-1"}
		out := recDecode(t, e.record("architect-a", inBoth))
		if len(out.Records) != 2 {
			t.Fatalf("records = %d, want 2", len(out.Records))
		}
		if !out.Records[0].Duplicate || out.Records[0].EventID != first.Records[0].EventID {
			t.Errorf("first record = %+v, want duplicate of %d", out.Records[0], first.Records[0].EventID)
		}
		if out.Records[1].Duplicate || out.Records[1].EventID == 0 {
			t.Errorf("second record = %+v, want new event", out.Records[1])
		}
	})
}

// TestRecordWalkthrough follows the design walkthrough through backfill,
// redispatch, landing notification and boarding retry.
func TestRecordWalkthrough(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	engineer1 := e.session("engineer-1")
	engineer2 := e.session("engineer-2")
	unit11 := e.item(KindUnit, 0, "Unit 11", 0)
	unit12 := e.item(KindUnit, 0, "Unit 12", 0)
	recMust(t, e.f.db.Create(&dependencyRow{
		ItemID: unit12, DependsOn: unit11, Until: EventLanded, Blocks: StepBoard, Reason: "wait for unit 11 landing",
	}).Error, "creating dependency")

	e.f.clock.Advance(time.Minute)
	e.event("architect-a", newEvent{Item: unit12, Event: EventDispatched, Assignee: engineer1})
	e.f.clock.Advance(time.Minute)
	e.event("engineer-1", newEvent{Item: unit12, Event: EventStarted, Branch: "feature/a"})
	e.f.clock.Advance(time.Minute)
	e.event("engineer-1", newEvent{Item: unit12, Event: EventSubmitted, Commit: recFullC1})
	e.f.clock.Advance(time.Minute)
	e.event("architect-a", newEvent{Item: unit12, Event: EventReturned, Note: "fix"})
	e.f.clock.Advance(time.Minute)
	e.event("engineer-1", newEvent{Item: unit12, Event: EventStarted, Branch: "feature/a"})
	e.f.clock.Advance(time.Minute)
	approved := e.event("architect-a", newEvent{Item: unit12, Event: EventApproved, Commit: recFullC2})

	metricsBeforeBackfill := len(e.metrics(unit12))
	recResolveTable(e, map[string]string{
		"c2c2c2c": recFullC2,
		"a1a1a1a": recFullTip,
		"b0b0b0b": recFullBase,
	})
	e.f.clock.Advance(2 * time.Minute)
	backfillAt := e.f.clock.Now()
	backfill := ledgerRecordInput{
		Items: []string{fmt.Sprint(unit12)}, Event: EventSubmitted, Commit: "c2c2c2c", Before: recBefore(approved),
	}
	backfillOut := recDecode(t, e.record("engineer-1", backfill))
	if backfillOut.Records[0].Duplicate || backfillOut.Records[0].Item.Status != "Approved" {
		t.Fatalf("backfill record = %+v, want new record and approved status", backfillOut.Records[0])
	}
	if !backfillOut.Records[0].At.Equal(backfillAt) {
		t.Fatalf("backfill at = %v, want %v", backfillOut.Records[0].At, backfillAt)
	}
	rows := e.events(unit12)
	wantEvents := []struct {
		event      Event
		commit     string
		backfilled bool
	}{
		{EventCreated, "", false},
		{EventDispatched, "", false},
		{EventStarted, "", false},
		{EventSubmitted, recFullC1, false},
		{EventReturned, "", false},
		{EventStarted, "", false},
		{EventSubmitted, recFullC2, true},
		{EventApproved, recFullC2, false},
	}
	if len(rows) != len(wantEvents) {
		t.Fatalf("event count = %d, want %d", len(rows), len(wantEvents))
	}
	for i, want := range wantEvents {
		if rows[i].Event != want.event || rows[i].Commit != want.commit || rows[i].Backfilled != want.backfilled {
			t.Errorf("event %d = {event:%s commit:%q backfilled:%t}, want %+v", i, rows[i].Event, rows[i].Commit, rows[i].Backfilled, want)
		}
	}
	if got := len(e.metrics(unit12)); got != metricsBeforeBackfill {
		t.Fatalf("metrics after backfill = %d, want %d", got, metricsBeforeBackfill)
	}

	e.f.clock.Advance(2 * time.Minute)
	dispatchAt := e.f.clock.Now()
	redispatch := ledgerRecordInput{Items: []string{fmt.Sprint(unit12)}, Event: EventDispatched, Assignee: "engineer-2"}
	redispatchOut := recDecode(t, e.record("architect-a", redispatch))
	if redispatchOut.Records[0].Item.Status != "Approved" {
		t.Fatalf("status after redispatch = %q, want Approved", redispatchOut.Records[0].Item.Status)
	}
	if row := e.itemRow(unit12); row.Assignee == nil || *row.Assignee != engineer2 {
		t.Fatalf("assignee after redispatch = %v, want engineer-2", row.Assignee)
	}
	loaded12 := e.loadItem(unit12)
	if !loaded12.StepStartedAt.Equal(dispatchAt) {
		t.Fatalf("step started at = %v, want dispatch at %v", loaded12.StepStartedAt, dispatchAt)
	}

	e.f.clock.Advance(time.Minute)
	err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		_, err := w.addEvent(newEvent{Item: unit11, Event: EventLanded, Commit: recFullOther})
		return err
	})
	recMust(t, err, "service landing unit 11")
	if !e.stepMet(unit12, StepBoard) {
		t.Fatalf("unit 12 board dependency not met after unit 11 landed")
	}
	depChangeFound := false
	for _, change := range e.changes(0) {
		if change.Kind != ChangeDependencyMet || change.ItemID == nil || *change.ItemID != unit12 {
			continue
		}
		var data DependencyData
		recMust(t, json.Unmarshal([]byte(change.Data), &data), "decoding dependency change")
		if data.Step == StepBoard && data.CausedByItem == unit11 && !data.Deleted {
			depChangeFound = true
		}
	}
	if !depChangeFound {
		t.Fatalf("no dependency-met change for unit 12 board")
	}

	e.f.clock.Advance(2 * time.Minute)
	boardedAt := e.f.clock.Now()
	boardsBefore := len(e.events(unit12))
	metricsBeforeBoard := len(e.metrics(unit12))
	changesBeforeBoard := e.lastSeq()
	board := ledgerRecordInput{
		Items: []string{fmt.Sprint(unit12)}, Event: EventBoarded,
		Branch: "segment-a", Commit: "a1a1a1a", Base: "b0b0b0b",
	}
	e.f.external.SegmentCommitsFn = func(_ context.Context, id external.ProjectID, tip, base string) ([]string, error) {
		if id != e.project || tip != recFullTip || base != recFullBase {
			t.Errorf("SegmentCommits(%d, %q, %q)", id, tip, base)
		}
		return []string{recFullTip, recFullMid}, nil
	}
	boardOut := recDecode(t, e.record("engineer-2", board))
	boardID := boardOut.Records[0].EventID
	if boardOut.Records[0].Duplicate || boardOut.Records[0].Item.Status != "Boarded" || !boardOut.Records[0].At.Equal(boardedAt) {
		t.Fatalf("board record = %+v, want new boarded at %v", boardOut.Records[0], boardedAt)
	}
	rows = e.events(unit12)
	if len(rows) != boardsBefore+1 {
		t.Fatalf("event count after board = %d, want %d", len(rows), boardsBefore+1)
	}
	boardedRow := rows[len(rows)-1]
	if boardedRow.ID != EventID(boardID) || boardedRow.Event != EventBoarded || boardedRow.BoardMet == nil || !*boardedRow.BoardMet {
		t.Fatalf("boarded row = %+v", boardedRow)
	}
	if segs := e.segments(EventID(boardID)); len(segs) != 2 {
		t.Fatalf("segment commits = %+v, want 2", segs)
	}
	var boardDuration *metricRow
	for _, row := range e.metrics(unit12) {
		if row.Name == "approved..boarded" {
			copyRow := row
			boardDuration = &copyRow
		}
	}
	if boardDuration == nil {
		t.Fatalf("approved..boarded metric missing")
	}
	if want := boardedAt.Sub(rows[7].At).Seconds(); boardDuration.Value != want {
		t.Fatalf("approved..boarded = %v, want %v", boardDuration.Value, want)
	}
	if got := len(e.metrics(unit12)); got != metricsBeforeBoard+1 {
		t.Fatalf("metrics after board = %d, want %d", got, metricsBeforeBoard+1)
	}
	if changes := e.changes(changesBeforeBoard); len(changes) == 0 || changes[0].Kind != ChangeEvent {
		t.Fatalf("board changes = %+v, want event change", changes)
	}

	e.f.clock.Advance(5 * time.Minute)
	retryAt := e.f.clock.Now()
	eventsBeforeRetry := len(e.events(unit12))
	metricsBeforeRetry := len(e.metrics(unit12))
	changesBeforeRetry := e.lastSeq()
	retryOut := recDecode(t, e.record("engineer-2", board))
	if !retryOut.Records[0].Duplicate || retryOut.Records[0].EventID != boardID {
		t.Fatalf("retry board = %+v, want duplicate %d", retryOut.Records[0], boardID)
	}
	if !retryOut.Records[0].At.Equal(boardedAt) {
		t.Fatalf("retry at = %v, want original %v (retry clock %v)", retryOut.Records[0].At, boardedAt, retryAt)
	}
	if retryOut.Records[0].Item.Status != "Boarded" {
		t.Fatalf("retry status = %q, want Boarded", retryOut.Records[0].Item.Status)
	}
	if got := len(e.events(unit12)); got != eventsBeforeRetry {
		t.Fatalf("events after retry = %d, want %d", got, eventsBeforeRetry)
	}
	if got := len(e.metrics(unit12)); got != metricsBeforeRetry {
		t.Fatalf("metrics after retry = %d, want %d", got, metricsBeforeRetry)
	}
	if got := e.changes(changesBeforeRetry); len(got) != 0 {
		t.Fatalf("changes after retry = %+v, want none", got)
	}
}

// TestRecordConcurrentDuplicate checks that two sessions recording the same
// event at the same time produce one event.
func TestRecordConcurrentDuplicate(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	e.session("architect-a")
	e.session("architect-b")
	unit := e.item(KindUnit, 0, "unit", 0)
	in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventWithdrawn, Note: "stop work"}

	type result struct {
		out ledgerRecordOutput
		err error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, as := range []string{"architect-a", "architect-b"} {
		as := as
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out, err := e.f.svc.recordEvents(withSession(context.Background(), as), in)
			results <- result{out: out, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	var records []ledgerRecordOutput
	for res := range results {
		if res.err != nil {
			t.Fatalf("concurrent record: %v", res.err)
		}
		records = append(records, res.out)
	}
	if len(records) != 2 {
		t.Fatalf("results = %d, want 2", len(records))
	}
	var firstID int64
	newCount, duplicateCount := 0, 0
	for _, out := range records {
		if len(out.Records) != 1 {
			t.Fatalf("records = %+v, want 1", out.Records)
		}
		rec := out.Records[0]
		if firstID == 0 {
			firstID = rec.EventID
		}
		if rec.EventID != firstID {
			t.Fatalf("event IDs differ: %d and %d", firstID, rec.EventID)
		}
		if rec.Duplicate {
			duplicateCount++
		} else {
			newCount++
		}
	}
	if newCount != 1 || duplicateCount != 1 {
		t.Fatalf("new=%d duplicate=%d, want 1 and 1", newCount, duplicateCount)
	}
	withdrawn := 0
	for _, row := range e.events(unit) {
		if row.Event == EventWithdrawn {
			withdrawn++
		}
	}
	if withdrawn != 1 {
		t.Fatalf("withdrawn events = %d, want 1", withdrawn)
	}
}

// TestRecordWritePhaseRechecksState places a change between the read phase and
// the write phase of ledger.record and checks that the write transaction sees
// it.
func TestRecordWritePhaseRechecksState(t *testing.T) {
	t.Parallel()

	t.Run("duplicate recorded during commit resolution", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("architect-b")
		unit := e.item(KindUnit, 0, "unit", 0)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Note: "c1"}
		acted := false
		var innerID int64
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			if !acted {
				acted = true
				out := recDecode(t, e.record("architect-b", in))
				if len(out.Records) != 1 || out.Records[0].Duplicate {
					t.Fatalf("inner record = %+v, want one new record", out.Records)
				}
				innerID = out.Records[0].EventID
			}
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		out := recDecode(t, e.record("architect-a", in))
		if len(out.Records) != 1 || !out.Records[0].Duplicate || out.Records[0].EventID != innerID {
			t.Fatalf("outer record = %+v, want duplicate of event %d", out.Records, innerID)
		}
		submitted := 0
		for _, row := range e.events(unit) {
			if row.Event == EventSubmitted {
				submitted++
			}
		}
		if submitted != 1 {
			t.Fatalf("submitted events = %d, want 1", submitted)
		}
	})

	t.Run("before deleted during commit resolution", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("architect-b")
		unit := e.item(KindUnit, 0, "unit", 0)
		target := e.event("architect-a", newEvent{Item: unit, Event: EventReplanned, Note: "later"})
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Before: recBefore(target),
		}
		acted := false
		var hookDump string
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			if !acted {
				acted = true
				res := e.f.call(t, "architect-b", "delete", ledgerDeleteInput{Event: int64(target), Reason: "wrong"})
				if res.Status != 200 {
					t.Fatalf("delete during hook status = %d body = %s", res.Status, res.Body)
				}
				hookDump = dbtest.Dump(t, e.f.db)
			}
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		if after := dbtest.Dump(t, e.f.db); after != hookDump {
			t.Fatalf("outer record changed the database after the hook\nhook:\n%s\nafter:\n%s", hookDump, after)
		}
	})

	t.Run("caller removed during commit resolution", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Note: "c1"}
		before := dbtest.Dump(t, e.f.db)
		acted := false
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			if !acted {
				acted = true
				e.f.sessions.mu.Lock()
				delete(e.f.sessions.byName, "architect-a")
				e.f.sessions.mu.Unlock()
			}
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		recRequireError(t, e.record("architect-a", in), apperr.NotRegistered)
		recRequireUnchanged(t, e, before)
	})

	t.Run("cause deleted during commit resolution", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("architect-b")
		unit := e.item(KindUnit, 0, "unit", 0)
		cause := e.event("architect-a", newEvent{Item: unit, Event: EventCompleted})
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1",
			Causes: []ledgerCauseInput{reportedCause("event", int64(cause))},
		}
		acted := false
		var hookDump string
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			if !acted {
				acted = true
				res := e.f.call(t, "architect-b", "delete", ledgerDeleteInput{Event: int64(cause), Reason: "wrong"})
				if res.Status != http.StatusOK {
					t.Fatalf("delete during hook status = %d body = %s", res.Status, res.Body)
				}
				hookDump = dbtest.Dump(t, e.f.db)
			}
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		recRequireError(t, e.record("architect-a", in), apperr.NotFound)
		if after := dbtest.Dump(t, e.f.db); after != hookDump {
			t.Fatalf("outer record changed the database after the hook\nhook:\n%s\nafter:\n%s", hookDump, after)
		}
	})

	t.Run("backfill cause moved past before during commit resolution", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		cause := e.event("architect-a", newEvent{Item: unit, Event: EventStarted})
		target := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1",
			Before: recBefore(target), Causes: []ledgerCauseInput{reportedCause("event", int64(cause))},
		}
		acted := false
		var hookDump string
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			if !acted {
				acted = true
				targetPos := 0
				for _, row := range e.events(unit) {
					if row.ID == target {
						targetPos = row.Position
					}
				}
				if targetPos == 0 {
					t.Fatal("before target position not found")
				}
				if err := e.f.db.Exec(`UPDATE events SET position = ? WHERE id = ?`, targetPos+1, cause).Error; err != nil {
					t.Fatalf("moving cause event: %v", err)
				}
				hookDump = dbtest.Dump(t, e.f.db)
			}
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		recRequireError(t, e.record("architect-a", in), apperr.InvalidArgument)
		if after := dbtest.Dump(t, e.f.db); after != hookDump {
			t.Fatalf("outer record changed the database after the hook\nhook:\n%s\nafter:\n%s", hookDump, after)
		}
	})

	t.Run("backfill cause rechecked after earlier backfill", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		e.session("architect-b")
		unit := e.item(KindUnit, 0, "unit", 0)
		cause := e.event("architect-a", newEvent{Item: unit, Event: EventStarted})
		target := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1", Note: "outer",
			Before: recBefore(target), Causes: []ledgerCauseInput{reportedCause("event", int64(cause))},
		}
		acted := false
		e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			if !acted {
				acted = true
				recDecode(t, e.record("architect-b", ledgerRecordInput{
					Items: []string{fmt.Sprint(unit)}, Event: EventReplanned, Note: "inserted", Before: recBefore(cause),
				}))
			}
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		}
		out := recDecode(t, e.record("architect-a", in))
		eventID := EventID(out.Records[0].EventID)
		got := reportedLatestByID(t, e.f, unit, eventID)
		if len(got.Causes) != 1 || got.Causes[0] != reportedWantCause("event", int64(cause)) {
			t.Fatalf("backfilled event causes = %+v, want event %d", got.Causes, cause)
		}
	})
}

// TestRecordFailEachWrite checks that failing any write statement rolls the
// whole tool call back and that repeating it succeeds.
func TestRecordFailEachWrite(t *testing.T) {
	t.Parallel()

	t.Run("metrics", func(t *testing.T) {
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventApproved,
			Metrics: []ledgerRecordMetric{recMetric("tokens", 42)},
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.record("architect-a", in)
			if res.Status != http.StatusOK {
				return fmt.Errorf("status %d code %q body %s", res.Status, res.Code, res.Body)
			}
			return nil
		})
		if got := len(e.events(unit)); got != 2 {
			t.Fatalf("events = %d, want created and approved", got)
		}
		metrics := e.metrics(unit)
		found := false
		for _, row := range metrics {
			if row.Name == "tokens" {
				found = true
				if row.Value != 42 || row.EventID == nil {
					t.Errorf("tokens metric = %+v", row)
				}
			}
		}
		if !found {
			t.Fatalf("tokens metric missing after FailEachWrite")
		}
	})
	t.Run("before", func(t *testing.T) {
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Commit: recFullC2})
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventReturned, Note: "fix", Before: recBefore(approved),
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.record("architect-a", in)
			if res.Status != http.StatusOK {
				return fmt.Errorf("status %d code %q body %s", res.Status, res.Code, res.Body)
			}
			return nil
		})
		rows := e.events(unit)
		if len(rows) != 3 {
			t.Fatalf("events = %d, want created, returned, approved", len(rows))
		}
		if rows[1].Event != EventReturned || !rows[1].Backfilled || rows[2].Event != EventApproved {
			t.Fatalf("event order = [%s, %s, %s]", rows[0].Event, rows[1].Event, rows[2].Event)
		}
	})
	t.Run("several items", func(t *testing.T) {
		e := newRecEnv(t)
		u1 := e.item(KindUnit, 0, "u1", 0)
		u2 := e.item(KindUnit, 0, "u2", 0)
		in := ledgerRecordInput{
			Items: []string{fmt.Sprint(u1), fmt.Sprint(u2)}, Event: EventWithdrawn, Note: "stop",
		}
		dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
			res := e.record("architect-a", in)
			if res.Status != http.StatusOK {
				return fmt.Errorf("status %d code %q body %s", res.Status, res.Code, res.Body)
			}
			return nil
		})
		for _, unit := range []ItemID{u1, u2} {
			rows := e.events(unit)
			if len(rows) != 2 || rows[1].Event != EventWithdrawn {
				t.Fatalf("item %d events = %+v, want created and withdrawn", unit, rows)
			}
		}
	})
}

const recListenerDocument = `{
  "http": {
    "listeners": {
      "main": {"address": "127.0.0.1:0", "write-timeout": "5m", "drain-timeout": "10s"}
    },
    "endpoints": {
      "api": {"listener": "main", "prefixes": ["/api"]}
    }
  }
}`

type recConfigSource struct {
	document []byte
}

func (recConfigSource) Scheme() string { return "record" }

func (s recConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}

type recLogger struct {
	logger *slog.Logger
}

func (l recLogger) Named(name string) *slog.Logger { return l.logger.With("module", name) }
func (l recLogger) Redaction() speedlog.Redaction  { return recRedaction{} }

type recRedaction struct{}

func (recRedaction) AddKeys(...string)                   {}
func (recRedaction) AddPattern(string, speedlog.Matcher) {}

type recListenerLogHandler struct {
	address chan<- string
}

func (h *recListenerLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recListenerLogHandler) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "an HTTP listener is listening" {
		return nil
	}
	var address string
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "address" {
			address = attr.Value.String()
			return false
		}
		return true
	})
	if address != "" {
		select {
		case h.address <- address:
		default:
		}
	}
	return nil
}

func (h *recListenerLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recListenerLogHandler) WithGroup(string) slog.Handler      { return h }

type recDrainAssembly struct {
	address  string
	cancel   context.CancelFunc
	result   chan error
	stopOnce sync.Once
	stopErr  error
}

func newRecDrainAssembly(t *testing.T, e *recEnv) *recDrainAssembly {
	t.Helper()
	addresses := make(chan string, 1)
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(core.Module{
		Name:     "record-test-logger",
		Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
		New: func(context.Context, *core.Registry) (any, error) {
			return recLogger{logger: slog.New(&recListenerLogHandler{address: addresses})}, nil
		},
	})
	reg.Register(speedhttp.Module())
	reg.Register(core.Module{
		Name:      "record-test-server",
		Requires:  []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Resources: []any{recConfigSource{document: []byte(recListenerDocument)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, err := core.Resolve[speedhttp.Router](reg)
			if err != nil {
				return err
			}
			api, err := router.Endpoint("api")
			if err != nil {
				return err
			}
			api.Use(speedhttp.Middleware{
				Name:  "record-test-session",
				Stage: speedhttp.StageIdentify,
				Handler: func(c *gin.Context) {
					if name := c.GetHeader("Devflow-Session"); name != "" {
						c.Request = c.Request.WithContext(withSession(c.Request.Context(), name))
					}
					c.Next()
				},
			})
			tl := recordTool()
			desc := tl.operation.Descriptor()
			api.Route(desc.Method, tl.spec.ResolvePath(desc.Path), tl.handler(e.f.svc))
			correct := correctTool()
			correctDesc := correct.operation.Descriptor()
			api.Route(correctDesc.Method, correct.spec.ResolvePath(correctDesc.Path), correct.handler(e.f.svc))
			return nil
		},
	})
	reader, err := speedconfig.Load(t.Context(), reg, []string{"--config", "record:config"})
	recMust(t, err, "loading the record listener config")
	reg.Supply(reader, speedconfig.ModuleName)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	a := &recDrainAssembly{cancel: cancel, result: result}
	select {
	case a.address = <-addresses:
	case err := <-result:
		cancel()
		t.Fatalf("the record listener assembly stopped before listening: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the record listener assembly did not listen within 5s")
	}
	t.Cleanup(func() {
		if err := a.stop(); err != nil {
			t.Errorf("the record listener assembly stopped with an error: %v", err)
		}
	})
	return a
}

func (a *recDrainAssembly) startDrain() {
	a.cancel()
}

func (a *recDrainAssembly) stop() error {
	a.stopOnce.Do(func() {
		a.cancel()
		select {
		case err := <-a.result:
			a.stopErr = err
		case <-time.After(5 * time.Second):
			a.stopErr = errors.New("the record listener assembly did not stop within 5s")
		}
	})
	return a.stopErr
}

type recHTTPResponse struct {
	status int
	body   []byte
}

func (a *recDrainAssembly) post(ctx context.Context, payload []byte) (recHTTPResponse, error) {
	return a.postTo(ctx, "/api/v1/ledger/record", payload)
}

func (a *recDrainAssembly) postTo(ctx context.Context, path string, payload []byte) (recHTTPResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://"+a.address+path, bytes.NewReader(payload))
	if err != nil {
		return recHTTPResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Devflow-Session", "architect-a")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return recHTTPResponse{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return recHTTPResponse{}, err
	}
	return recHTTPResponse{status: resp.StatusCode, body: body}, nil
}

type recHang struct {
	entered  chan struct{}
	release  chan struct{}
	canceled chan error
	once     sync.Once
}

func newRecHang(t *testing.T) *recHang {
	t.Helper()
	h := &recHang{
		entered:  make(chan struct{}, 1),
		release:  make(chan struct{}),
		canceled: make(chan error, 1),
	}
	t.Cleanup(h.unblock)
	return h
}

func (h *recHang) unblock() {
	h.once.Do(func() { close(h.release) })
}

func (h *recHang) block(ctx context.Context) error {
	select {
	case h.entered <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		select {
		case h.canceled <- ctx.Err():
		default:
		}
		return ctx.Err()
	case <-h.release:
		select {
		case h.canceled <- nil:
		default:
		}
		return errors.New("record lookup released after the test stopped waiting")
	}
}

func (h *recHang) requireEntered(t *testing.T) {
	t.Helper()
	select {
	case <-h.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the hanging lookup was not called within 3s")
	}
}

func (h *recHang) requireCanceled(t *testing.T) {
	t.Helper()
	select {
	case err := <-h.canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("lookup context error = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the hanging lookup context was not canceled within 3s")
	}
}

type recHTTPOutcome struct {
	response recHTTPResponse
	err      error
}

func recPostRecord(t *testing.T, a *recDrainAssembly, payload []byte) <-chan recHTTPOutcome {
	t.Helper()
	outcomes := make(chan recHTTPOutcome, 1)
	go func() {
		response, err := a.post(context.Background(), payload)
		outcomes <- recHTTPOutcome{response: response, err: err}
	}()
	return outcomes
}

func recAwaitStopping(t *testing.T, outcome recHTTPOutcome) {
	t.Helper()
	if outcome.err != nil {
		t.Fatalf("record request failed: %v", outcome.err)
	}
	if outcome.response.status != http.StatusServiceUnavailable {
		t.Fatalf("record status = %d, want 503; body = %s", outcome.response.status, outcome.response.body)
	}
	var problem struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(outcome.response.body, &problem); err != nil {
		t.Fatalf("decoding problem %s: %v", outcome.response.body, err)
	}
	code, ok := apperr.FromType(problem.Type)
	if !ok || code != apperr.Stopping {
		t.Fatalf("problem type = %q, want %q", problem.Type, "urn:devflow:stopping")
	}
}

type recRecordOutcome struct {
	out ledgerRecordOutput
	err error
}

func recStartDirectRecord(t *testing.T, e *recEnv, ctx context.Context, in ledgerRecordInput) <-chan recRecordOutcome {
	t.Helper()
	outcomes := make(chan recRecordOutcome, 1)
	go func() {
		out, err := e.f.svc.recordEvents(ctx, in)
		outcomes <- recRecordOutcome{out: out, err: err}
	}()
	return outcomes
}

func recAwaitCanceled(t *testing.T, outcomes <-chan recRecordOutcome) {
	t.Helper()
	select {
	case outcome := <-outcomes:
		if !errors.Is(outcome.err, context.Canceled) {
			t.Fatalf("record error = %v, want context.Canceled", outcome.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("record did not return within 3s after request context cancellation")
	}
}

func TestRecordDrainAndCancel(t *testing.T) {
	t.Parallel()

	t.Run("ResolveCommit waits then drain returns stopping", func(t *testing.T) {
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		hang := newRecHang(t)
		e.f.external.ResolveCommitFn = func(ctx context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			return external.Commit{}, external.CommitUnknown, hang.block(ctx)
		}
		before := dbtest.Dump(t, e.f.db)
		assembly := newRecDrainAssembly(t, e)
		payload, err := json.Marshal(ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1",
		})
		recMust(t, err, "encoding the record request")
		outcomes := recPostRecord(t, assembly, payload)
		hang.requireEntered(t)
		assembly.startDrain()
		select {
		case outcome := <-outcomes:
			recAwaitStopping(t, outcome)
		case <-time.After(2 * time.Second):
			t.Fatal("record did not return stopping within 2s after drain began")
		}
		hang.requireCanceled(t)
		if err := assembly.stop(); err != nil {
			t.Fatalf("stopping the listener assembly: %v", err)
		}
		recRequireUnchanged(t, e, before)
	})

	t.Run("SegmentCommits waits then drain returns stopping", func(t *testing.T) {
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		hang := newRecHang(t)
		e.f.external.SegmentCommitsFn = func(ctx context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			return nil, hang.block(ctx)
		}
		before := dbtest.Dump(t, e.f.db)
		assembly := newRecDrainAssembly(t, e)
		payload, err := json.Marshal(ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventBoarded,
			Branch: "segment-1", Commit: "abcdef1", Base: "1234567",
		})
		recMust(t, err, "encoding the record request")
		outcomes := recPostRecord(t, assembly, payload)
		hang.requireEntered(t)
		assembly.startDrain()
		select {
		case outcome := <-outcomes:
			recAwaitStopping(t, outcome)
		case <-time.After(2 * time.Second):
			t.Fatal("record did not return stopping within 2s after drain began")
		}
		hang.requireCanceled(t)
		if err := assembly.stop(); err != nil {
			t.Fatalf("stopping the listener assembly: %v", err)
		}
		if got := e.f.external.callCount("SegmentCommits"); got != 1 {
			t.Fatalf("SegmentCommits calls = %d, want 1", got)
		}
		recRequireUnchanged(t, e, before)
	})

	t.Run("ResolveCommit returns request context cancellation", func(t *testing.T) {
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		hang := newRecHang(t)
		e.f.external.ResolveCommitFn = func(ctx context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
			return external.Commit{}, external.CommitUnknown, hang.block(ctx)
		}
		before := dbtest.Dump(t, e.f.db)
		ctx, cancel := context.WithCancel(withSession(context.Background(), "architect-a"))
		outcomes := recStartDirectRecord(t, e, ctx, ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1",
		})
		hang.requireEntered(t)
		cancel()
		recAwaitCanceled(t, outcomes)
		hang.requireCanceled(t)
		recRequireUnchanged(t, e, before)
	})

	t.Run("SegmentCommits returns request context cancellation", func(t *testing.T) {
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		recResolveTable(e, map[string]string{"abcdef1": recFullC1, "1234567": recFullBase})
		hang := newRecHang(t)
		e.f.external.SegmentCommitsFn = func(ctx context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
			return nil, hang.block(ctx)
		}
		before := dbtest.Dump(t, e.f.db)
		ctx, cancel := context.WithCancel(withSession(context.Background(), "architect-a"))
		outcomes := recStartDirectRecord(t, e, ctx, ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventBoarded,
			Branch: "segment-1", Commit: "abcdef1", Base: "1234567",
		})
		hang.requireEntered(t)
		cancel()
		recAwaitCanceled(t, outcomes)
		hang.requireCanceled(t)
		if got := e.f.external.callCount("SegmentCommits"); got != 1 {
			t.Fatalf("SegmentCommits calls = %d, want 1", got)
		}
		recRequireUnchanged(t, e, before)
	})
}

// TestRecordRetiredAssignee checks that a dispatch refuses a retired session as
// assignee, also one retired between the read and the write, names the session
// that took over its work and writes nothing.
func TestRecordRetiredAssignee(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		handOver  bool
		afterRead bool
		detailHas []string
	}{
		{name: "handed over", handOver: true, detailHas: []string{"assignee", "engineer-old", "retired", "engineer-new"}},
		{name: "retired without hand-over", detailHas: []string{"assignee", "engineer-old", "retired", "without a hand-over"}},
		{
			name: "retired between read and write", handOver: true, afterRead: true,
			detailHas: []string{"assignee", "engineer-old", "retired", "engineer-new"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newRecEnv(t)
			caller, err := e.f.sessions.ByName(nil, "architect-a")
			recMust(t, err, "looking up architect-a")
			e.session("engineer-old")
			successor := e.session("engineer-new")
			unit := e.item(KindUnit, 0, "unit", 0)
			var handedOverTo session.SessionID
			if tc.handOver {
				handedOverTo = successor
			}
			retire := func() {
				retireFakeSession(t, e.f.sessions, "engineer-old", e.f.clock.Now(), caller.ID, handedOverTo)
			}
			if tc.afterRead {
				e.f.sessions.onceAfterByName("engineer-old", retire)
			} else {
				retire()
			}
			before := dbtest.Dump(t, e.f.db)

			in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-old"}
			detail := recRequireError(t, e.record("architect-a", in), apperr.InvalidState)
			for _, want := range tc.detailHas {
				if !strings.Contains(detail, want) {
					t.Errorf("detail %q does not contain %q", detail, want)
				}
			}
			if !tc.handOver && strings.Contains(detail, "engineer-new") {
				t.Errorf("detail %q names engineer-new for a retirement without a hand-over", detail)
			}
			recRequireUnchanged(t, e, before)
		})
	}
}
