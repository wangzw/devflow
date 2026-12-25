package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/worker"
)

type testDatabase struct {
	handle *gorm.DB
}

func (d testDatabase) DB() *gorm.DB           { return d.handle }
func (testDatabase) Dialect() speeddb.Dialect { return speeddb.SQLite }
func (testDatabase) BlindIndex(string) string { return "" }
func (testDatabase) Open(context.Context, string) (*gorm.DB, error) {
	return nil, nil
}

type capturedRoute struct {
	method string
	path   string
}

type capturingEndpoint struct {
	routes []capturedRoute
}

func (e *capturingEndpoint) Route(method, path string, handlers ...gin.HandlerFunc) {
	e.routes = append(e.routes, capturedRoute{method: method, path: path})
}

func (e *capturingEndpoint) Use(speedhttp.Middleware) {}

func (e *capturingEndpoint) Accepting() bool { return false }

type capturingRouter struct {
	endpoints map[string]*capturingEndpoint
}

func newCapturingRouter(names ...string) *capturingRouter {
	r := &capturingRouter{endpoints: make(map[string]*capturingEndpoint, len(names))}
	for _, name := range names {
		r.endpoints[name] = &capturingEndpoint{}
	}
	return r
}

func (r *capturingRouter) Endpoint(name string) (speedhttp.Endpoint, error) {
	endpoint, ok := r.endpoints[name]
	if !ok {
		return nil, errors.New("unknown endpoint " + name)
	}
	return endpoint, nil
}

func (r *capturingRouter) Endpoints() []string {
	names := make([]string, 0, len(r.endpoints))
	for name := range r.endpoints {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func supply(t *testing.T, reg *core.Registry, name string, token any, instance any) {
	t.Helper()
	reg.Register(core.Module{
		Name:     name,
		Provides: []core.Provision{{Token: token}},
	})
	reg.Supply(instance, name)
}

// TestTablesBuilt checks every ledger table and its columns exist.
func TestTablesBuilt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	var tables []string
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name <> 'db_migrations' ORDER BY name").Scan(&tables).Error
	})
	if err != nil {
		t.Fatalf("listing tables: %v", err)
	}
	wantTables := []string{
		"agent_links", "corrections", "decisions", "defect_origin_units", "defect_origins", "dependencies",
		"event_causes", "event_changes", "event_sizes", "events", "items",
		"ledger_changes", "ledger_positions", "metrics", "origin_trace_fixes", "origin_trace_lines",
		"origin_traces", "pending", "segment_commits", "waits",
	}
	if !reflect.DeepEqual(tables, wantTables) {
		t.Fatalf("tables = %v, want %v", tables, wantTables)
	}

	columns := map[string][]string{
		"agent_links": {
			"id", "project_id", "item_id", "kind", "ref", "at", "by",
			"removed_at", "removed_by", "remove_reason",
		},
		"items": {
			"id", "project_id", "kind", "parent", "title", "issue", "branch", "owner", "assignee",
			"ended_start_met", "ended_board_met", "ended_children_ended",
		},
		"dependencies": {
			"item_id", "depends_on", "until", "blocks", "reason",
		},
		"defect_origins": {
			"item_id", "unknown", "at", "by",
		},
		"defect_origin_units": {
			"item_id", "origin_item_id",
		},
		"events": {
			"id", "item_id", "position", "at", "by", "event", "commit", "base", "branch",
			"assignee", "note", "backfilled", "start_met", "board_met", "children_ended",
			"deleted_at", "deleted_by", "delete_reason", "commit_at", "reason", "occurred_at",
		},
		"event_causes": {
			"event_id", "position", "kind", "ref",
		},
		"event_changes": {
			"event_id", "state", "base", "tip", "version", "rules", "object_format", "digest", "files", "updated_at",
		},
		"event_sizes": {
			"event_id", "state", "base", "base_derived", "commits",
			"code_files", "code_added", "code_deleted",
			"test_files", "test_added", "test_deleted",
			"docs_files", "docs_added", "docs_deleted",
			"generated_files", "generated_added", "generated_deleted",
			"rules", "foreign_item",
		},
		"corrections": {
			"id", "project_id", "event_id", "decision_id", "at", "by", "why", "before",
		},
		"decisions": {
			"id", "project_id", "item_id", "at", "by", "question", "options", "choice", "reason", "undo", "source",
		},
		"pending": {
			"id", "project_id", "item_id", "kind", "question", "context", "options",
			"recommendation", "raised_at", "raised_by", "resolution", "resolved_at", "resolved_by", "session_id",
		},
		"waits": {
			"id", "project_id", "item_id", "kind", "waited_session_id", "waited_item_id",
			"reason", "started_at", "started_by", "start_occurred_at",
			"ended_at", "ended_by", "ended_how", "end_occurred_at",
		},
		"metrics": {
			"project_id", "item_id", "event_id", "name", "value", "at",
		},
		"segment_commits": {
			"event_id", "commit",
		},
		"origin_traces": {
			"event_id", "item_id", "state", "detail", "traced_at",
		},
		"origin_trace_fixes": {
			"event_id", "fix_commit", "state", "detail", "timeouts", "traced_at",
		},
		"origin_trace_lines": {
			"event_id", "fix_commit", "commit", "origin_item_id", "lines",
		},
		"ledger_changes": {
			"seq", "project_id", "item_id", "kind", "ref", "at", "by", "data",
		},
		"ledger_positions": {
			"name", "seq",
		},
	}
	for table, want := range columns {
		var rows []struct {
			Name string
		}
		err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Raw("PRAGMA table_info(\"" + table + "\")").Scan(&rows).Error
		})
		if err != nil {
			t.Fatalf("reading columns of %s: %v", table, err)
		}
		got := make([]string, len(rows))
		for i, row := range rows {
			got[i] = row.Name
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("columns of %s = %v, want %v", table, got, want)
		}
	}
}

func execInsert(tx *gorm.DB, query string, args ...any) (int64, error) {
	result := tx.Exec(query, args...)
	if result.Error != nil {
		return 0, result.Error
	}
	var id int64
	if err := tx.Raw("SELECT last_insert_rowid()").Scan(&id).Error; err != nil {
		return 0, err
	}
	return id, nil
}

// TestTablesAutoIncrement checks IDs are not reused after deletion in autoincrement tables.
func TestTablesAutoIncrement(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	at := f.clock.Now()

	cases := []struct {
		name string
		run  func(tx *gorm.DB) (int64, int64, error)
	}{
		{
			name: "items",
			run: func(tx *gorm.DB) (int64, int64, error) {
				first, err := execInsert(tx, "INSERT INTO items (project_id, kind, title, branch) VALUES (1, 'task', 'first', '')")
				if err != nil {
					return 0, 0, err
				}
				if err = tx.Exec("DELETE FROM items WHERE id = ?", first).Error; err != nil {
					return 0, 0, err
				}
				second, err := execInsert(tx, "INSERT INTO items (project_id, kind, title, branch) VALUES (1, 'task', 'second', '')")
				return first, second, err
			},
		},
		{
			name: "events",
			run: func(tx *gorm.DB) (int64, int64, error) {
				item, err := execInsert(tx, "INSERT INTO items (project_id, kind, title, branch) VALUES (1, 'unit', 'item', '')")
				if err != nil {
					return 0, 0, err
				}
				first, err := execInsert(tx, "INSERT INTO events (item_id, position, at, event) VALUES (?, 1, ?, 'created')", item, at)
				if err != nil {
					return 0, 0, err
				}
				if err = tx.Exec("DELETE FROM events WHERE id = ?", first).Error; err != nil {
					return 0, 0, err
				}
				second, err := execInsert(tx, "INSERT INTO events (item_id, position, at, event) VALUES (?, 2, ?, 'started')", item, at)
				return first, second, err
			},
		},
		{
			name: "decisions",
			run: func(tx *gorm.DB) (int64, int64, error) {
				first, err := execInsert(tx, "INSERT INTO decisions (project_id, at, question, options) VALUES (1, ?, 'q', '[]')", at)
				if err != nil {
					return 0, 0, err
				}
				if err = tx.Exec("DELETE FROM decisions WHERE id = ?", first).Error; err != nil {
					return 0, 0, err
				}
				second, err := execInsert(tx, "INSERT INTO decisions (project_id, at, question, options) VALUES (1, ?, 'q2', '[]')", at)
				return first, second, err
			},
		},
		{
			name: "pending",
			run: func(tx *gorm.DB) (int64, int64, error) {
				first, err := execInsert(tx, "INSERT INTO pending (project_id, kind, question, raised_at) VALUES (1, 'blocker', 'q', ?)", at)
				if err != nil {
					return 0, 0, err
				}
				if err = tx.Exec("DELETE FROM pending WHERE id = ?", first).Error; err != nil {
					return 0, 0, err
				}
				second, err := execInsert(tx, "INSERT INTO pending (project_id, kind, question, raised_at) VALUES (1, 'blocker', 'q2', ?)", at)
				return first, second, err
			},
		},
		{
			name: "waits",
			run: func(tx *gorm.DB) (int64, int64, error) {
				first, err := execInsert(tx, "INSERT INTO waits (project_id, kind, reason, started_at, started_by) VALUES (1, 'load', 'first', ?, 1)", at)
				if err != nil {
					return 0, 0, err
				}
				if err = tx.Exec("DELETE FROM waits WHERE id = ?", first).Error; err != nil {
					return 0, 0, err
				}
				second, err := execInsert(tx, "INSERT INTO waits (project_id, kind, reason, started_at, started_by) VALUES (1, 'load', 'second', ?, 1)", at)
				return first, second, err
			},
		},
		{
			name: "agent_links",
			run: func(tx *gorm.DB) (int64, int64, error) {
				item, err := execInsert(tx, "INSERT INTO items (project_id, kind, title, branch) VALUES (1, 'unit', 'item', '')")
				if err != nil {
					return 0, 0, err
				}
				first, err := execInsert(tx, `INSERT INTO agent_links (project_id, item_id, kind, ref, at, "by") VALUES (1, ?, 'workflow', 'wf_first', ?, 1)`, item, at)
				if err != nil {
					return 0, 0, err
				}
				if err = tx.Exec("DELETE FROM agent_links WHERE id = ?", first).Error; err != nil {
					return 0, 0, err
				}
				second, err := execInsert(tx, `INSERT INTO agent_links (project_id, item_id, kind, ref, at, "by") VALUES (1, ?, 'workflow', 'wf_second', ?, 1)`, item, at)
				return first, second, err
			},
		},
		{
			name: "ledger_changes",
			run: func(tx *gorm.DB) (int64, int64, error) {
				first, err := execInsert(tx, "INSERT INTO ledger_changes (project_id, kind, at) VALUES (1, 'event', ?)", at)
				if err != nil {
					return 0, 0, err
				}
				if err = tx.Exec("DELETE FROM ledger_changes WHERE seq = ?", first).Error; err != nil {
					return 0, 0, err
				}
				second, err := execInsert(tx, "INSERT INTO ledger_changes (project_id, kind, at) VALUES (1, 'event', ?)", at)
				return first, second, err
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var first, second int64
			err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
				var runErr error
				first, second, runErr = tc.run(tx)
				return runErr
			})
			if err != nil {
				t.Fatalf("insert and delete cycle for %s: %v", tc.name, err)
			}
			if first <= 0 {
				t.Fatalf("%s first ID = %d, want positive", tc.name, first)
			}
			if second <= first {
				t.Fatalf("%s reused or decreased ID: first %d, second %d", tc.name, first, second)
			}
		})
	}
}

// TestTablesIssueUnique checks (project_id, issue) uniqueness only when issue is set.
func TestTablesIssueUnique(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	insert := func(project int64, title string, issue any) error {
		return dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Exec("INSERT INTO items (project_id, kind, title, branch, issue) VALUES (?, 'unit', ?, '', ?)", project, title, issue).Error
		})
	}

	if err := insert(1, "a", nil); err != nil {
		t.Fatalf("insert first item without issue: %v", err)
	}
	if err := insert(1, "b", nil); err != nil {
		t.Fatalf("insert second item without issue: %v", err)
	}
	if err := insert(1, "c", 5); err != nil {
		t.Fatalf("insert item with issue: %v", err)
	}
	if err := insert(1, "d", 5); err == nil {
		t.Fatal("insert duplicate issue in the same project succeeded")
	}
	if err := insert(2, "e", 5); err != nil {
		t.Fatalf("insert same issue in another project: %v", err)
	}
}

// TestTablesPositionRow checks positionRow reads, writes, and updates ledger_positions.
func TestTablesPositionRow(t *testing.T) {
	t.Parallel()
	if got := (positionRow{}).TableName(); got != "ledger_positions" {
		t.Fatalf("positionRow table name = %q, want ledger_positions", got)
	}
	f := newFixture(t)
	row := positionRow{Name: "external-changes", Seq: 1}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("creating position row: %v", err)
	}
	var rows []positionRow
	if err := f.db.Where("name = ?", "external-changes").Find(&rows).Error; err != nil {
		t.Fatalf("reading position row: %v", err)
	}
	if len(rows) != 1 || rows[0].Name != "external-changes" || rows[0].Seq != 1 {
		t.Fatalf("position rows = %+v, want external-changes with seq 1", rows)
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Model(&positionRow{}).Where("name = ?", "external-changes").Update("seq", 7).Error
	}); err != nil {
		t.Fatalf("updating position row: %v", err)
	}
	rows = nil
	if err := f.db.Where("name = ?", "external-changes").Find(&rows).Error; err != nil {
		t.Fatalf("reading updated position row: %v", err)
	}
	if len(rows) != 1 || rows[0].Seq != 7 {
		t.Fatalf("updated position rows = %+v, want seq 7", rows)
	}
}

// TestTablesItemIndexes checks item and event lookups use indexes.
func TestTablesItemIndexes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	queries := []string{
		"SELECT * FROM metrics WHERE item_id = 101",
		"SELECT * FROM metrics WHERE event_id = 101",
		"SELECT * FROM pending WHERE item_id = 101",
		"SELECT * FROM decisions WHERE item_id = 101",
	}
	for _, query := range queries {
		var plans []struct {
			Detail string `gorm:"column:detail"`
		}
		if err := f.db.Raw("EXPLAIN QUERY PLAN " + query).Scan(&plans).Error; err != nil {
			t.Fatalf("explaining %q: %v", query, err)
		}
		var details []string
		indexed := false
		for _, plan := range plans {
			details = append(details, plan.Detail)
			if strings.Contains(plan.Detail, "SEARCH") && strings.Contains(plan.Detail, "USING INDEX") {
				indexed = true
			}
		}
		if !indexed {
			t.Errorf("plan for %q = %v, want SEARCH using an index", query, details)
		}
	}
}

// TestTablesRowContract checks nullable columns store NULL and text columns store empty strings.
func TestTablesRowContract(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	item := itemRow{ProjectID: 7, Kind: KindTask, Title: "task"}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&item).Error
	}); err != nil {
		t.Fatalf("creating item row: %v", err)
	}
	if item.ID == 0 {
		t.Fatal("created item row has zero ID")
	}

	var storedItems []struct {
		Parent   *int64  `gorm:"column:parent"`
		Issue    *int64  `gorm:"column:issue"`
		Branch   *string `gorm:"column:branch"`
		Owner    *int64  `gorm:"column:owner"`
		Assignee *int64  `gorm:"column:assignee"`
	}
	if err := f.db.Table("items").Where("id = ?", item.ID).Find(&storedItems).Error; err != nil {
		t.Fatalf("reading item row: %v", err)
	}
	if len(storedItems) != 1 {
		t.Fatalf("read %d item rows, want 1", len(storedItems))
	}
	stored := storedItems[0]
	if stored.Parent != nil || stored.Issue != nil || stored.Owner != nil || stored.Assignee != nil {
		t.Errorf("empty IDs stored as non-NULL: parent=%v issue=%v owner=%v assignee=%v",
			stored.Parent, stored.Issue, stored.Owner, stored.Assignee)
	}
	if stored.Branch == nil || *stored.Branch != "" {
		t.Errorf("empty text branch = %v, want empty string", stored.Branch)
	}

	event := eventRow{ItemID: item.ID, Position: 1, At: f.clock.Now(), Event: EventCreated}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&event).Error
	}); err != nil {
		t.Fatalf("creating event row: %v", err)
	}
	var storedEvents []eventRow
	if err := f.db.Table("events").Where("id = ?", event.ID).Find(&storedEvents).Error; err != nil {
		t.Fatalf("reading event row: %v", err)
	}
	if len(storedEvents) != 1 {
		t.Fatalf("read %d event rows, want 1", len(storedEvents))
	}
	storedEvent := storedEvents[0]
	if storedEvent.By != nil || storedEvent.Assignee != nil || storedEvent.StartMet != nil ||
		storedEvent.BoardMet != nil || storedEvent.ChildrenEnded != nil ||
		storedEvent.DeletedAt != nil || storedEvent.DeletedBy != nil {
		t.Errorf("empty event columns stored as non-NULL: %+v", storedEvent)
	}
	if storedEvent.Commit != "" || storedEvent.Base != "" || storedEvent.Branch != "" ||
		storedEvent.Note != "" || storedEvent.DeleteReason != "" || storedEvent.Reason != "" {
		t.Errorf("empty event text columns are not empty strings: %+v", storedEvent)
	}
	if storedEvent.OccurredAt != nil || storedEvent.CommitAt != nil {
		t.Errorf("empty event time columns stored as non-NULL: occurred_at=%v commit_at=%v", storedEvent.OccurredAt, storedEvent.CommitAt)
	}
	if storedEvent.Backfilled {
		t.Error("event backfilled stored true")
	}

	sid := session.SessionID(9)
	decision := decisionRow{
		ProjectID: 7,
		ItemID:    &item.ID,
		At:        f.clock.Now(),
		By:        &sid,
		Question:  "which?",
		Options:   `["a","b"]`,
		Choice:    "a",
		Reason:    "because",
		Undo:      "none",
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&decision).Error
	}); err != nil {
		t.Fatalf("creating decision row: %v", err)
	}
	var storedDecisions []decisionRow
	if err := f.db.Table("decisions").Where("id = ?", decision.ID).Find(&storedDecisions).Error; err != nil {
		t.Fatalf("reading decision row: %v", err)
	}
	if len(storedDecisions) != 1 {
		t.Fatalf("read %d decision rows, want 1", len(storedDecisions))
	}
	gotDecision, err := storedDecisions[0].decision()
	if err != nil {
		t.Fatalf("converting decision row: %v", err)
	}
	wantDecision := Decision{
		ID:       decision.ID,
		Project:  7,
		Item:     item.ID,
		Question: "which?",
		Options:  []string{"a", "b"},
		Choice:   "a",
		Reason:   "because",
		Undo:     "none",
		By:       sid,
		At:       f.clock.Now(),
		Source:   "session",
	}
	if !reflect.DeepEqual(gotDecision, wantDecision) {
		t.Errorf("decision() = %+v, want %+v", gotDecision, wantDecision)
	}

	pending := pendingRow{
		ProjectID:      7,
		ItemID:         &item.ID,
		Kind:           PendingBlocker,
		Question:       "blocked?",
		Context:        "details",
		Options:        `["x","y"]`,
		Recommendation: "x",
		RaisedAt:       f.clock.Now(),
		RaisedBy:       &sid,
	}
	if err = dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&pending).Error
	}); err != nil {
		t.Fatalf("creating pending row: %v", err)
	}
	var storedPendings []pendingRow
	if err = f.db.Table("pending").Where("id = ?", pending.ID).Find(&storedPendings).Error; err != nil {
		t.Fatalf("reading pending row: %v", err)
	}
	if len(storedPendings) != 1 {
		t.Fatalf("read %d pending rows, want 1", len(storedPendings))
	}
	gotPending, err := storedPendings[0].pending()
	if err != nil {
		t.Fatalf("converting pending row: %v", err)
	}
	wantPending := Pending{
		ID:             pending.ID,
		Project:        7,
		Item:           item.ID,
		Kind:           PendingBlocker,
		Question:       "blocked?",
		Context:        "details",
		Options:        []string{"x", "y"},
		Recommendation: "x",
		RaisedBy:       sid,
		RaisedAt:       f.clock.Now(),
	}
	if !reflect.DeepEqual(gotPending, wantPending) {
		t.Errorf("pending() = %+v, want %+v", gotPending, wantPending)
	}

	if _, err := (decisionRow{Options: "not json"}).decision(); err == nil {
		t.Error("invalid decision options JSON returned no error")
	}
	if _, err := (pendingRow{Options: "not json"}).pending(); err == nil {
		t.Error("invalid pending options JSON returned no error")
	}
}

// TestModuleProvides checks the module name, requirements, provisions, and idle state.
func TestModuleProvides(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := Module(Options{Clock: f.clock})
	if m.Name != ModuleName {
		t.Fatalf("module name = %q, want %q", m.Name, ModuleName)
	}

	wantRequires := map[reflect.Type]bool{
		reflect.TypeOf((*speeddb.Database)(nil)): false,
		reflect.TypeOf((*speedhttp.Router)(nil)): false,
		reflect.TypeOf((*external.Service)(nil)): false,
		reflect.TypeOf((*session.Service)(nil)):  false,
		reflect.TypeOf((*speedlog.Logger)(nil)):  true,
	}
	if len(m.Requires) != len(wantRequires) {
		t.Fatalf("module requires %d tokens, want %d", len(m.Requires), len(wantRequires))
	}
	for _, req := range m.Requires {
		optional, ok := wantRequires[reflect.TypeOf(req.Token)]
		if !ok {
			t.Errorf("unexpected requirement token %T", req.Token)
			continue
		}
		if req.Optional != optional {
			t.Errorf("requirement %T optional = %v, want %v", req.Token, req.Optional, optional)
		}
	}

	wantProvides := []reflect.Type{
		reflect.TypeOf((*Service)(nil)),
		reflect.TypeOf((*worker.Idler)(nil)),
	}
	gotProvides := make([]reflect.Type, len(m.Provides))
	for i, prov := range m.Provides {
		gotProvides[i] = reflect.TypeOf(prov.Token)
	}
	if !reflect.DeepEqual(gotProvides, wantProvides) {
		t.Fatalf("module provides %v, want %v", gotProvides, wantProvides)
	}

	instance := any(f.svc)
	for _, prov := range m.Provides {
		capability := reflect.TypeOf(prov.Token).Elem()
		if !reflect.TypeOf(instance).Implements(capability) {
			t.Errorf("module instance %T does not implement provided capability %s", instance, capability)
		}
	}
	if !f.svc.Idle() {
		t.Error("idle instance reported busy")
	}
}

// TestModuleFakeDoubles checks the fake session and external doubles behave as tests expect.
func TestModuleFakeDoubles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	projectID := f.external.addProject("example/app")
	sessionID := f.sessions.add("architect", projectID)
	ctx := withSession(t.Context(), "architect")
	caller, err := f.sessions.Require(ctx, f.db)
	if err != nil {
		t.Fatalf("Require: %v", err)
	}
	if caller.Session.ID != sessionID || caller.Session.Name != "architect" {
		t.Fatalf("Require returned %+v, want session %d architect", caller, sessionID)
	}
	if _, err = f.sessions.Require(t.Context(), f.db); err == nil {
		t.Fatal("Require without a session returned no error")
	} else if code, _ := apperr.CodeOf(err); code != apperr.NoSessionKey {
		t.Fatalf("Require without a session code = %q, want no-session-key", code)
	}
	project, err := f.sessions.ProjectOf(ctx, f.db, "EXAMPLE/APP")
	if err != nil {
		t.Fatalf("ProjectOf explicit: %v", err)
	}
	if project.ID != projectID {
		t.Fatalf("ProjectOf explicit returned project %d, want %d", project.ID, projectID)
	}
	project, err = f.sessions.ProjectOf(ctx, f.db, "")
	if err != nil {
		t.Fatalf("ProjectOf default: %v", err)
	}
	if project.ID != projectID {
		t.Fatalf("ProjectOf default returned project %d, want %d", project.ID, projectID)
	}

	if _, _, err = f.external.Locate(t.Context(), "/tmp"); err != nil {
		t.Fatalf("Locate outside a transaction: %v", err)
	}
	if got := f.external.callCount("Locate"); got != 1 {
		t.Fatalf("Locate call count = %d, want 1", got)
	}
	f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		return external.Commit{SHA: sha}, external.CommitExists, nil
	}
	commit, state, err := f.external.ResolveCommit(t.Context(), projectID, "abcdef1")
	if err != nil || commit.SHA != "abcdef1" || state != external.CommitExists {
		t.Fatalf("ResolveCommit = %+v, %q, %v", commit, state, err)
	}

	ch := f.external.Subscribe()
	f.external.addChange(external.Change{ProjectID: projectID, Kind: external.ChangeTargetMoved})
	select {
	case <-ch:
	default:
		t.Fatal("Subscribe channel was not signaled by addChange")
	}
	changes, err := f.external.Changes(f.db, 0, 10)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	if len(changes) != 1 || changes[0].Seq != 1 {
		t.Fatalf("Changes = %+v, want one change with Seq 1", changes)
	}
	f.external.signal()
	select {
	case <-ch:
	default:
		t.Fatal("Subscribe channel was not signaled by signal")
	}
}

type recordingTB struct {
	testing.TB
	mu     sync.Mutex
	errors []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recordingTB) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}

// TestModuleFakeExternalConcurrentWrites checks external calls pass while another writer holds the lock briefly.
func TestModuleFakeExternalConcurrentWrites(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	e.session("architect-a")
	item := e.item(KindUnit, 0, "unit")
	e.event("", newEvent{Item: item, Event: EventCreated})
	at := e.f.clock.Now()
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 5; i++ {
			err := e.f.svc.write(t.Context(), at, func(w *writer) error {
				_, addErr := w.addEvent(newEvent{Item: item, Event: EventReplanned, Note: fmt.Sprintf("plan %d", i)})
				return addErr
			})
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	deadline := time.After(20 * time.Second)
	calls := 0
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("concurrent write: %v", err)
			}
			if calls == 0 {
				t.Fatal("ResolveCommit was not called while writes ran")
			}
			return
		case <-deadline:
			t.Fatal("concurrent writes timed out")
		default:
			if _, _, err := e.f.external.ResolveCommit(t.Context(), e.project, "abcdef1"); err != nil {
				t.Fatalf("ResolveCommit outside a transaction: %v", err)
			}
			calls++
			time.Sleep(200 * time.Microsecond)
		}
	}
}

// TestModuleFakeExternalConcurrentWritesWhileLockHeld checks an external call outside a transaction succeeds while another goroutine holds the write lock.
func TestModuleFakeExternalConcurrentWritesWhileLockHeld(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- f.svc.write(t.Context(), f.clock.Now(), func(w *writer) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	_, _, err := f.external.ResolveCommit(t.Context(), project, "abcdef1")
	close(release)
	if writeErr := <-done; writeErr != nil {
		t.Fatalf("concurrent write: %v", writeErr)
	}
	if err != nil {
		t.Fatalf("ResolveCommit outside a transaction: %v", err)
	}
}

// TestModuleFakeExternalRejectsInsideWrite checks an external call inside a write transaction is reported.
func TestModuleFakeExternalRejectsInsideWrite(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	recorder := &recordingTB{TB: t}
	old := f.external.t
	f.external.t = recorder
	defer func() { f.external.t = old }()

	err := f.svc.write(t.Context(), f.clock.Now(), func(w *writer) error {
		_, _, callErr := f.external.ResolveCommit(t.Context(), project, "abcdef1")
		return callErr
	})
	if err != nil {
		t.Fatalf("write calling external service: %v", err)
	}
	reports := recorder.recorded()
	if len(reports) == 0 {
		t.Fatal("ResolveCommit inside a write transaction was not reported")
	}
	if !strings.Contains(reports[0], "must run outside a write transaction") {
		t.Errorf("report = %q, want the outside-transaction error", reports[0])
	}
}

// TestModuleLifecycle checks Init registers routes matching tools and Start and Stop handle the landing loop.
func TestModuleLifecycle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := Module(Options{Clock: f.clock})
	router := newCapturingRouter(apiEndpoint)

	reg := core.New()
	supply(t, reg, "test-db", (*speeddb.Database)(nil), testDatabase{handle: f.db})
	supply(t, reg, "test-router", (*speedhttp.Router)(nil), router)
	supply(t, reg, "test-external", (*external.Service)(nil), f.external)
	supply(t, reg, "test-session", (*session.Service)(nil), f.sessions)

	instance, err := m.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("module New: %v", err)
	}
	svc, ok := instance.(*service)
	if !ok || svc == nil {
		t.Fatalf("module New returned %T, want *service", instance)
	}

	if err := m.Init(t.Context(), reg, instance); err != nil {
		t.Fatalf("module Init: %v", err)
	}
	endpoint := router.endpoints[apiEndpoint]
	seen := make(map[string]bool)
	for _, route := range endpoint.routes {
		if len(route.path) < len("/api/v1/ledger/") || route.path[:len("/api/v1/ledger/")] != "/api/v1/ledger/" {
			t.Errorf("route %s %s is not under /api/v1/ledger/", route.method, route.path)
		}
		key := route.method + " " + route.path
		if seen[key] {
			t.Errorf("duplicate route %s", key)
		}
		seen[key] = true
	}
	want := make(map[string]bool)
	for _, tl := range tools() {
		if !tl.implemented() {
			continue
		}
		desc := tl.operation.Descriptor()
		want[desc.Method+" "+tl.spec.ResolvePath(desc.Path)] = true
	}
	if len(want) == 0 {
		t.Fatal("tools() has no implemented tools")
	}
	if len(seen) != len(want) {
		t.Errorf("registered routes = %d, want %d: got %v, want %v", len(seen), len(want), seen, want)
	}
	for key := range want {
		if !seen[key] {
			t.Errorf("route %s was not registered", key)
		}
	}
	for key := range seen {
		if !want[key] {
			t.Errorf("route %s is not an implemented tool", key)
		}
	}

	if err := m.Stop(t.Context(), reg, instance); err != nil {
		t.Fatalf("module Stop before Start: %v", err)
	}
	if err := m.Stop(t.Context(), reg, instance); err != nil {
		t.Fatalf("module second Stop before Start: %v", err)
	}
	if err := m.Stop(t.Context(), reg, nil); err != nil {
		t.Fatalf("module Stop with nil instance: %v", err)
	}

	if err := m.Start(t.Context(), reg, instance); err != nil {
		t.Fatalf("module Start: %v", err)
	}
	if !svc.Idle() {
		t.Error("module instance is not idle after Start")
	}
	if err := m.Stop(t.Context(), reg, instance); err != nil {
		t.Fatalf("module Stop after Start: %v", err)
	}
}

// TestModuleLifecycleLogger checks Start wires the host logger under the ledger module name.
func TestModuleLifecycleLogger(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := Module(Options{Clock: f.clock})

	var logBuf bytes.Buffer
	hostLogger := recLogger{logger: slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))}

	reg := core.New()
	supply(t, reg, "test-db", (*speeddb.Database)(nil), testDatabase{handle: f.db})
	supply(t, reg, "test-external", (*external.Service)(nil), f.external)
	supply(t, reg, "test-session", (*session.Service)(nil), f.sessions)
	supply(t, reg, "test-logger", (*speedlog.Logger)(nil), hostLogger)

	instance, err := m.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("module New: %v", err)
	}
	svc, ok := instance.(*service)
	if !ok || svc == nil {
		t.Fatalf("module New returned %T, want *service", instance)
	}
	if err := m.Start(t.Context(), reg, instance); err != nil {
		t.Fatalf("module Start: %v", err)
	}
	if err := m.Stop(t.Context(), reg, instance); err != nil {
		t.Fatalf("module Stop: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := svc.Corrections(f.db.WithContext(ctx), external.ProjectID(1), f.clock.Now()); !errors.Is(err, context.Canceled) || got != 0 {
		t.Fatalf("Corrections with canceled context = (%d, %v), want (0, context canceled)", got, err)
	}
	if logBuf.Len() != 0 {
		t.Errorf("canceled Corrections wrote logs: %q", logBuf.String())
	}

	const callbackName = "ledger-test-fail-module-corrections"
	if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "corrections" {
			tx.AddError(errors.New("module corrections injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering corrections failure: %v", err)
	}
	t.Cleanup(func() {
		if err := f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing corrections failure: %v", err)
		}
	})
	if got, err := svc.Corrections(f.db, external.ProjectID(1), f.clock.Now()); err == nil || got != 0 {
		t.Fatalf("Corrections with failed query = (%d, %v), want (0, error)", got, err)
	}

	line := strings.TrimSpace(logBuf.String())
	if line == "" {
		t.Fatal("Corrections failure wrote no log through the module logger")
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatalf("decoding Corrections log %q: %v", line, err)
	}
	if record["msg"] != "ledger: counting corrections failed" {
		t.Errorf("Corrections log msg = %v, want ledger: counting corrections failed", record["msg"])
	}
	if record["module"] != ModuleName {
		t.Errorf("Corrections log module = %v, want %q", record["module"], ModuleName)
	}
	if text, _ := record["error"].(string); !strings.Contains(text, "module corrections injected failure") {
		t.Errorf("Corrections log error = %v, want module corrections injected failure", record["error"])
	}
}
