package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

var ledgerTestDBTemplateDir string

// TestMain sets a fixed non-UTC local zone so response timezone conversion is observable on any host,
// puts gin in test mode before any test builds an engine, lowers sqlIDChunkSize to
// chunkTestChunkSize once before any test runs, and owns the directory of the shared database
// template.
func TestMain(m *testing.M) {
	time.Local = time.FixedZone("UTC+8", 8*60*60)
	gin.SetMode(gin.TestMode)
	dir, err := os.MkdirTemp("", "devflow-ledger-test-db-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ledger tests: creating database template directory: %v\n", err)
		os.Exit(1)
	}
	ledgerTestDBTemplateDir = dir
	sqlIDChunkSize = chunkTestChunkSize
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil && code == 0 {
		fmt.Fprintf(os.Stderr, "ledger tests: removing database template directory: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

type ptEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
}

func newPTEnv(t *testing.T) *ptEnv {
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
	return &ptEnv{t: t, f: f, project: project}
}

func (e *ptEnv) session(name string) session.SessionID {
	return e.f.sessions.add(name, e.project)
}

func (e *ptEnv) sessionIn(name string, project external.ProjectID) session.SessionID {
	return e.f.sessions.add(name, project)
}

func (e *ptEnv) item(kind Kind, parent ItemID, title string, issue int) ItemID {
	e.t.Helper()
	return e.itemIn(e.project, kind, parent, title, issue)
}

func (e *ptEnv) itemIn(project external.ProjectID, kind Kind, parent ItemID, title string, issue int) ItemID {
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
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("creating item: %v", err)
	}
	e.f.event(e.t, "", newEvent{Item: row.ID, Event: EventCreated})
	return row.ID
}

func (e *ptEnv) raise(as string, args any) toolResult {
	e.t.Helper()
	return e.f.call(e.t, as, "raise", args)
}

func (e *ptEnv) resolve(as string, args any) toolResult {
	e.t.Helper()
	return e.f.call(e.t, as, "resolve", args)
}

type ptRaiseResult struct {
	ID PendingID `json:"id"`
}

type ptResolveResult struct {
	ID         PendingID `json:"id"`
	ResolvedAt time.Time `json:"resolved_at"`
}

func ptRequireOK(t *testing.T, res toolResult) {
	t.Helper()
	if res.Status != 200 || res.Code != "" {
		t.Fatalf("status = %d, code = %q, want 200; body = %s", res.Status, res.Code, res.Body)
	}
}

func ptDecodeRaise(t *testing.T, res toolResult) ptRaiseResult {
	t.Helper()
	ptRequireOK(t, res)
	var out ptRaiseResult
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding raise response %s: %v", res.Body, err)
	}
	if out.ID == 0 {
		t.Fatalf("raise returned id 0: %s", res.Body)
	}
	return out
}

func ptDecodeResolve(t *testing.T, res toolResult) ptResolveResult {
	t.Helper()
	ptRequireOK(t, res)
	var out ptResolveResult
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding resolve response %s: %v", res.Body, err)
	}
	if out.ID == 0 || out.ResolvedAt.IsZero() {
		t.Fatalf("resolve returned zero fields: %s", res.Body)
	}
	return out
}

func ptRequireError(t *testing.T, res toolResult, want apperr.Code) string {
	t.Helper()
	if res.Status < 400 {
		t.Fatalf("status = %d, want an error; body = %s", res.Status, res.Body)
	}
	if res.Code != want {
		t.Fatalf("error code = %q, want %q; status = %d; body = %s", res.Code, want, res.Status, res.Body)
	}
	if status := apperr.Status(want); res.Status != status {
		t.Fatalf("status = %d, want %d for code %q", res.Status, status, want)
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

func (e *ptEnv) pendings(f Filter) []Pending {
	e.t.Helper()
	out, err := e.pendingsErr(f)
	if err != nil {
		e.t.Fatalf("loading pendings: %v", err)
	}
	return out
}

func (e *ptEnv) pendingsErr(f Filter) ([]Pending, error) {
	var out []Pending
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = e.f.svc.Pendings(tx, f)
		return err
	})
	return out, err
}

func (e *ptEnv) pendingSpans(id ItemID, since time.Time) []Span {
	e.t.Helper()
	out, err := e.pendingSpansErr(id, since)
	if err != nil {
		e.t.Fatalf("loading pending spans: %v", err)
	}
	return out
}

func (e *ptEnv) pendingSpansErr(id ItemID, since time.Time) ([]Span, error) {
	var out []Span
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = e.f.svc.PendingSpans(tx, id, since)
		return err
	})
	return out, err
}

func (e *ptEnv) lastSeq() int64 {
	e.t.Helper()
	var seq int64
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		seq, err = e.f.svc.LastSeq(tx)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading last sequence: %v", err)
	}
	return seq
}

func (e *ptEnv) changes(after int64) []Change {
	e.t.Helper()
	var out []Change
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = e.f.svc.Changes(tx, after, 0)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading changes: %v", err)
	}
	return out
}

func (e *ptEnv) pendingRow(id PendingID) pendingRow {
	e.t.Helper()
	var rows []pendingRow
	if err := e.f.db.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		e.t.Fatalf("loading pending %d: %v", id, err)
	}
	if len(rows) != 1 {
		e.t.Fatalf("pending %d has %d rows", id, len(rows))
	}
	return rows[0]
}

func (e *ptEnv) pendingCount() int64 {
	e.t.Helper()
	var count int64
	if err := e.f.db.Model(&pendingRow{}).Count(&count).Error; err != nil {
		e.t.Fatalf("counting pendings: %v", err)
	}
	return count
}

func (e *ptEnv) insertPendingAt(item ItemID, raised, resolved time.Time, question string) PendingID {
	e.t.Helper()
	row := pendingRow{
		ProjectID: e.project,
		Kind:      PendingDecision,
		Question:  question,
		RaisedAt:  raised,
	}
	if item != 0 {
		v := item
		row.ItemID = &v
	}
	if !resolved.IsZero() {
		v := resolved
		row.ResolvedAt = &v
	}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("creating pending: %v", err)
	}
	return row.ID
}

func ptCheckPendingIDs(t *testing.T, got []Pending, want []PendingID) {
	t.Helper()
	ids := make([]PendingID, len(got))
	for i, p := range got {
		ids[i] = p.ID
	}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("pending IDs = %v, want %v", ids, want)
	}
}

func ptSpanEqual(a, b Span) bool {
	if !a.From.Equal(b.From) {
		return false
	}
	if a.To.IsZero() != b.To.IsZero() {
		return false
	}
	return a.To.IsZero() || a.To.Equal(b.To)
}

func ptCheckSpans(t *testing.T, got, want []Span) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("spans = %+v, want %+v", got, want)
	}
	for i := range want {
		if !ptSpanEqual(got[i], want[i]) {
			t.Fatalf("span %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func ptBoolPtr(v bool) *bool { return &v }

func ptPendingIDValue(id PendingID) any { return id }

// TestRaiseRequirementsAndPendings checks raising pendings stores content, time, and changes.
func TestRaiseRequirementsAndPendings(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	arch := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 41)
	base := e.f.clock.Now()
	baseline := e.lastSeq()

	res := e.raise("architect-a", map[string]any{
		"item":           strconv.Itoa(int(unit)),
		"kind":           PendingDecision,
		"question":       "Which storage?",
		"context":        "Need durable records",
		"options":        []string{"sqlite", "postgres"},
		"recommendation": "sqlite",
	})
	first := ptDecodeRaise(t, res)

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(res.Body, &raw); err != nil {
		t.Fatalf("decoding raise response object: %v", err)
	}
	if len(raw) != 1 || strings.HasPrefix(string(raw["id"]), `"`) {
		t.Fatalf("raise response = %s, want only a numeric id", res.Body)
	}

	got := e.pendings(Filter{Pending: first.ID})
	if len(got) != 1 {
		t.Fatalf("raised pending count = %d, want 1", len(got))
	}
	p := got[0]
	if p.ID != first.ID || p.Project != e.project || p.Item != unit || p.Kind != PendingDecision ||
		p.Question != "Which storage?" || p.Context != "Need durable records" ||
		p.Recommendation != "sqlite" || !reflect.DeepEqual(p.Options, []string{"sqlite", "postgres"}) ||
		p.RaisedBy != arch || !p.RaisedAt.Equal(base) || p.Resolution != "" || p.ResolvedBy != 0 || !p.ResolvedAt.IsZero() {
		t.Fatalf("raised pending = %+v", p)
	}

	e.f.clock.Advance(time.Minute)
	t2 := e.f.clock.Now()
	second := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"kind":     PendingBlocker,
		"question": "External system failed?",
		"context":  "The external system is unavailable",
	}))
	if second.ID == first.ID {
		t.Fatalf("second pending reused id %d", second.ID)
	}
	got = e.pendings(Filter{Pending: second.ID})
	if len(got) != 1 {
		t.Fatalf("second pending count = %d, want 1", len(got))
	}
	p2 := got[0]
	if p2.ID != second.ID || p2.Project != e.project || p2.Item != 0 || p2.Kind != PendingBlocker ||
		p2.Question != "External system failed?" || p2.Context != "The external system is unavailable" ||
		p2.Recommendation != "" || len(p2.Options) != 0 || p2.RaisedBy != arch || !p2.RaisedAt.Equal(t2) {
		t.Fatalf("second pending = %+v", p2)
	}

	changes := e.changes(baseline)
	if len(changes) != 2 {
		t.Fatalf("changes after raising = %d, want 2: %+v", len(changes), changes)
	}
	wantChanges := []struct {
		id   PendingID
		item ItemID
		at   time.Time
	}{
		{id: first.ID, item: unit, at: base},
		{id: second.ID, item: 0, at: t2},
	}
	for i, want := range wantChanges {
		c := changes[i]
		if c.Kind != ChangePendingRaised || c.Project != e.project || c.Item != want.item ||
			c.Ref != int64(want.id) || c.By != arch || !c.At.Equal(want.at) || len(c.Data) != 0 {
			t.Errorf("change %d = %+v, want pending-raised ref %d item %d by %d at %v", i, c, want.id, want.item, arch, want.at)
		}
	}
}

// TestRaiseProjectResolution checks ledger.raise resolves project and item references and refuses mismatches.
func TestRaiseProjectResolution(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	otherProject := e.f.external.addProject("other/lib")
	e.session("architect-a")
	e.sessionIn("other-default", otherProject)
	e.f.sessions.add("no-default", 0)
	item := e.item(KindUnit, 0, "unit", 7)
	otherItem := e.itemIn(otherProject, KindUnit, 0, "other unit", 8)

	raise := func(as string, args any) PendingID {
		t.Helper()
		return ptDecodeRaise(t, e.raise(as, args)).ID
	}
	baseArgs := func(kind string) map[string]any {
		return map[string]any{"kind": kind, "question": "q", "context": "c"}
	}

	itemProject := raise("no-default", map[string]any{
		"item": strconv.Itoa(int(otherItem)), "kind": PendingDecision, "question": "q", "context": "c",
	})
	if p := e.pendings(Filter{Pending: itemProject})[0]; p.Project != otherProject || p.Item != otherItem {
		t.Fatalf("item without project = %+v, want project %d item %d", p, otherProject, otherItem)
	}

	matching := raise("architect-a", map[string]any{
		"item": strconv.Itoa(int(item)), "project": "example/app", "kind": PendingDecision, "question": "q", "context": "c",
	})
	if p := e.pendings(Filter{Pending: matching})[0]; p.Project != e.project || p.Item != item {
		t.Fatalf("item with matching project = %+v", p)
	}

	defaultArgs := baseArgs(PendingBlocker)
	defaultArgs["question"] = "default project"
	defaultID := raise("architect-a", defaultArgs)
	if p := e.pendings(Filter{Pending: defaultID})[0]; p.Project != e.project || p.Item != 0 {
		t.Fatalf("session default project pending = %+v", p)
	}

	explicitArgs := baseArgs(PendingBlocker)
	explicitArgs["project"] = "other/lib"
	explicitArgs["question"] = "explicit project"
	explicitID := raise("architect-a", explicitArgs)
	if p := e.pendings(Filter{Pending: explicitID})[0]; p.Project != otherProject || p.Item != 0 {
		t.Fatalf("explicit project pending = %+v", p)
	}

	nullItem := raise("architect-a", json.RawMessage(`{"item":null,"kind":"blocker","question":"null item","context":"c"}`))
	if p := e.pendings(Filter{Pending: nullItem})[0]; p.Project != e.project || p.Item != 0 {
		t.Fatalf("null item pending = %+v", p)
	}

	byIssue := raise("architect-a", map[string]any{
		"item": "#7", "kind": PendingDecision, "question": "issue ref", "context": "c",
	})
	if p := e.pendings(Filter{Pending: byIssue})[0]; p.Project != e.project || p.Item != item {
		t.Fatalf("issue ref pending = %+v", p)
	}
	byFullName := raise("architect-a", map[string]any{
		"item": "other/lib#8", "kind": PendingDecision, "question": "full name ref", "context": "c",
	})
	if p := e.pendings(Filter{Pending: byFullName})[0]; p.Project != otherProject || p.Item != otherItem {
		t.Fatalf("full name ref pending = %+v", p)
	}

	beforeCount := e.pendingCount()
	baseline := e.lastSeq()
	mismatchArgs := baseArgs(PendingDecision)
	mismatchArgs["question"] = "mismatch"
	mismatchArgs["item"] = strconv.Itoa(int(item))
	mismatchArgs["project"] = "other/lib"
	ptRequireError(t, e.raise("architect-a", mismatchArgs), apperr.InvalidArgument)

	emptyRefArgs := baseArgs(PendingDecision)
	emptyRefArgs["question"] = "empty item"
	emptyRefArgs["item"] = ""
	ptRequireError(t, e.raise("architect-a", emptyRefArgs), apperr.InvalidArgument)

	if got := e.pendingCount(); got != beforeCount {
		t.Fatalf("failed raises changed pending count from %d to %d", beforeCount, got)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("failed raises appended changes up to %d, want %d", seq, baseline)
	}
}

// TestRaiseValidationAndWhitespace checks ledger.raise validates required fields and preserves whitespace.
func TestRaiseValidationAndWhitespace(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	e.session("engineer-1")
	baseline := e.lastSeq()

	cases := []struct {
		name      string
		as        string
		args      any
		want      apperr.Code
		detailHas []string
	}{
		{
			name: "missing session comes before validation",
			as:   "nobody",
			args: map[string]any{},
			want: apperr.NotRegistered,
		},
		{
			name:      "missing kind",
			as:        "architect-a",
			args:      map[string]any{"question": "q", "context": "c"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"kind"},
		},
		{
			name:      "blank kind",
			as:        "architect-a",
			args:      map[string]any{"kind": "   ", "question": "q", "context": "c"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"kind"},
		},
		{
			name:      "invalid kind",
			as:        "architect-a",
			args:      map[string]any{"kind": "question", "question": "q", "context": "c"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"kind", "question"},
		},
		{
			name:      "missing question",
			as:        "architect-a",
			args:      map[string]any{"kind": PendingDecision, "context": "c"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"question"},
		},
		{
			name:      "blank question",
			as:        "architect-a",
			args:      map[string]any{"kind": PendingDecision, "question": " \t\n", "context": "c"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"question"},
		},
		{
			name:      "missing context",
			as:        "architect-a",
			args:      map[string]any{"kind": PendingDecision, "question": "q"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"context"},
		},
		{
			name:      "blank context",
			as:        "architect-a",
			args:      map[string]any{"kind": PendingDecision, "question": "q", "context": "\n"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"context"},
		},
		{
			name: "blank option",
			as:   "architect-a",
			args: map[string]any{
				"kind": PendingDecision, "question": "q", "context": "c", "options": []string{"ok", "  "},
			},
			want:      apperr.InvalidArgument,
			detailHas: []string{"options"},
		},
		{
			name: "bad item ref",
			as:   "architect-a",
			args: map[string]any{
				"item": "not-a-ref", "kind": PendingDecision, "question": "q", "context": "c",
			},
			want: apperr.InvalidArgument,
		},
		{
			name: "missing item",
			as:   "architect-a",
			args: map[string]any{
				"item": "9999", "kind": PendingDecision, "question": "q", "context": "c",
			},
			want: apperr.NotFound,
		},
		{
			name: "unknown project",
			as:   "architect-a",
			args: map[string]any{
				"project": "missing/project", "kind": PendingDecision, "question": "q", "context": "c",
			},
			want: apperr.UnknownProject,
		},
		{
			name: "unknown top-level field",
			as:   "architect-a",
			args: json.RawMessage(`{"kind":"decision","question":"q","context":"c","extra":true}`),
			want: apperr.InvalidArgument,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			res := e.raise(tc.as, tc.args)
			detail := ptRequireError(t, res, tc.want)
			for _, want := range tc.detailHas {
				if !strings.Contains(detail, want) {
					t.Errorf("detail %q does not contain %q", detail, want)
				}
			}
		})
	}
	if got := e.pendingCount(); got != 0 {
		t.Fatalf("failed raises left %d pending rows", got)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("failed raises appended changes up to %d, want %d", seq, baseline)
	}

	first := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"kind":           PendingDecision,
		"question":       "  Which one?  ",
		"context":        " line one\nline two ",
		"options":        []string{" a ", "b "},
		"recommendation": "  pick a  ",
	}))
	p := e.pendings(Filter{Pending: first.ID})[0]
	if p.Question != "  Which one?  " || p.Context != " line one\nline two " ||
		!reflect.DeepEqual(p.Options, []string{" a ", "b "}) || p.Recommendation != "  pick a  " {
		t.Fatalf("stored content changed whitespace: %+v", p)
	}
}

// TestRaiseDuplicateRules checks pending duplicate detection for retries, sessions, options order, and resolved rows.
func TestRaiseDuplicateRules(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	e.session("architect-b")
	unit := e.item(KindUnit, 0, "unit", 0)
	baseline := e.lastSeq()

	args := map[string]any{
		"item":           strconv.Itoa(int(unit)),
		"kind":           PendingDecision,
		"question":       "Which one?",
		"context":        "Details",
		"options":        []string{"a", "b"},
		"recommendation": "a",
	}
	first := ptDecodeRaise(t, e.raise("architect-a", args))
	if got := e.pendingCount(); got != 1 {
		t.Fatalf("pending count after first raise = %d, want 1", got)
	}
	if seq := e.lastSeq(); seq != baseline+1 {
		t.Fatalf("last seq after first raise = %d, want %d", seq, baseline+1)
	}

	e.f.clock.Advance(time.Minute)
	dup := ptDecodeRaise(t, e.raise("architect-a", args))
	if dup.ID != first.ID {
		t.Fatalf("duplicate raise returned id %d, want %d", dup.ID, first.ID)
	}
	if got := e.pendingCount(); got != 1 {
		t.Fatalf("duplicate raise changed pending count to %d", got)
	}
	if seq := e.lastSeq(); seq != baseline+1 {
		t.Fatalf("duplicate raise appended changes up to %d, want %d", seq, baseline+1)
	}

	other := ptDecodeRaise(t, e.raise("architect-b", args))
	if other.ID == first.ID {
		t.Fatalf("another session reused id %d", first.ID)
	}

	reorderedArgs := make(map[string]any, len(args))
	for k, v := range args {
		reorderedArgs[k] = v
	}
	reorderedArgs["options"] = []string{"b", "a"}
	reordered := ptDecodeRaise(t, e.raise("architect-a", reorderedArgs))
	if reordered.ID == first.ID || reordered.ID == other.ID {
		t.Fatalf("reordered options reused id %d", reordered.ID)
	}

	resolved := ptDecodeResolve(t, e.resolve("architect-b", map[string]any{
		"pending":    ptPendingIDValue(first.ID),
		"resolution": "answered",
	}))
	if resolved.ID != first.ID {
		t.Fatalf("resolved id = %d, want %d", resolved.ID, first.ID)
	}
	afterResolved := ptDecodeRaise(t, e.raise("architect-a", args))
	if afterResolved.ID == first.ID || afterResolved.ID == other.ID || afterResolved.ID == reordered.ID {
		t.Fatalf("re-raising resolved content reused id %d", afterResolved.ID)
	}
	if got := e.pendingCount(); got != 4 {
		t.Fatalf("pending count after re-raise = %d, want 4", got)
	}
	if changes := e.changes(baseline); len(changes) != 5 {
		t.Fatalf("change count = %d, want 5: %+v", len(changes), changes)
	}
}

// TestRaiseDuplicateContentFields checks changing each pending content field gives a new pending and change.
func TestRaiseDuplicateContentFields(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	e.f.external.addProject("other/lib")
	unit1 := e.item(KindUnit, 0, "unit 1", 0)
	unit2 := e.item(KindUnit, 0, "unit 2", 0)
	baseline := e.lastSeq()

	seen := make(map[PendingID]bool)
	recordUnique := func(name string, args map[string]any) PendingID {
		t.Helper()
		before := e.lastSeq()
		id := ptDecodeRaise(t, e.raise("architect-a", args)).ID
		if seen[id] {
			t.Errorf("%s returned existing id %d, want a new one", name, id)
		}
		seen[id] = true
		changes := e.changes(before)
		if len(changes) != 1 || changes[0].Kind != ChangePendingRaised || changes[0].Ref != int64(id) {
			t.Errorf("%s appended changes %+v, want one pending-raised ref %d", name, changes, id)
		}
		return id
	}
	clone := func(src map[string]any) map[string]any {
		out := make(map[string]any, len(src)+1)
		for k, v := range src {
			out[k] = v
		}
		return out
	}

	baseA := map[string]any{
		"item":           strconv.Itoa(int(unit1)),
		"kind":           PendingDecision,
		"question":       "Which one?",
		"context":        "Details",
		"options":        []string{"a", "b"},
		"recommendation": "a",
	}
	recordUnique("baseline", baseA)

	variants := []struct {
		name  string
		apply func(map[string]any)
	}{
		{"other item", func(m map[string]any) { m["item"] = strconv.Itoa(int(unit2)) }},
		{"without item", func(m map[string]any) { delete(m, "item") }},
		{"kind", func(m map[string]any) { m["kind"] = PendingBlocker }},
		{"question", func(m map[string]any) { m["question"] = "Another question?" }},
		{"context", func(m map[string]any) { m["context"] = "Other details" }},
		{"recommendation", func(m map[string]any) { m["recommendation"] = "b" }},
	}
	for _, variant := range variants {
		args := clone(baseA)
		variant.apply(args)
		recordUnique(variant.name, args)
	}

	baseB := map[string]any{
		"kind":           PendingDecision,
		"question":       "Project level?",
		"context":        "Details",
		"options":        []string{"a", "b"},
		"recommendation": "a",
	}
	recordUnique("project baseline", baseB)
	projectArgs := clone(baseB)
	projectArgs["project"] = "other/lib"
	recordUnique("other project", projectArgs)

	if got := e.pendingCount(); got != int64(len(seen)) {
		t.Errorf("pending count = %d, want %d", got, len(seen))
	}
	if seq := e.lastSeq(); seq != baseline+int64(len(seen)) {
		t.Errorf("last seq = %d, want %d", seq, baseline+int64(len(seen)))
	}
}

// TestResolveRequirements checks resolving a pending records its result, time, and pending-resolved change.
func TestResolveRequirements(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	arch := e.session("architect-a")
	eng := e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 5)
	pendingID := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"item":           strconv.Itoa(int(unit)),
		"kind":           PendingDecision,
		"question":       "Which storage?",
		"context":        "Need durability",
		"options":        []string{"sqlite", "postgres"},
		"recommendation": "sqlite",
	})).ID

	e.f.clock.Advance(time.Minute)
	resolvedAt := e.f.clock.Now()
	baseline := e.lastSeq()
	res := e.resolve("engineer-1", map[string]any{
		"pending":    ptPendingIDValue(pendingID),
		"resolution": "use sqlite",
	})
	out := ptDecodeResolve(t, res)
	if out.ID != pendingID || !out.ResolvedAt.Equal(resolvedAt) {
		t.Fatalf("resolve output = %+v, want id %d at %v", out, pendingID, resolvedAt)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(res.Body, &raw); err != nil {
		t.Fatalf("decoding resolve response object: %v", err)
	}
	if len(raw) != 2 || strings.HasPrefix(string(raw["id"]), `"`) {
		t.Fatalf("resolve response = %s, want id and resolved_at", res.Body)
	}
	var rawResolvedAt string
	if err := json.Unmarshal(raw["resolved_at"], &rawResolvedAt); err != nil {
		t.Fatalf("decoding resolved_at: %v", err)
	}
	if want := "2026-01-02T11:05:05+08:00"; rawResolvedAt != want {
		t.Fatalf("resolved_at = %q, want local RFC 3339 %q", rawResolvedAt, want)
	}

	got := e.pendings(Filter{Pending: pendingID})
	if len(got) != 1 {
		t.Fatalf("resolved pending count = %d, want 1", len(got))
	}
	p := got[0]
	if p.Resolution != "use sqlite" || p.ResolvedBy != eng || !p.ResolvedAt.Equal(resolvedAt) ||
		p.RaisedBy != arch || p.Item != unit {
		t.Fatalf("resolved pending = %+v", p)
	}
	if got := e.pendings(Filter{Pending: pendingID, Unresolved: true}); len(got) != 0 {
		t.Fatalf("resolved pending still listed as unresolved: %+v", got)
	}

	var decisions []decisionRow
	if err := e.f.db.Find(&decisions).Error; err != nil {
		t.Fatalf("loading decisions: %v", err)
	}
	if len(decisions) != 0 {
		t.Fatalf("user reply created %d decisions: %+v", len(decisions), decisions)
	}

	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after resolve = %d, want 1: %+v", len(changes), changes)
	}
	c := changes[0]
	if c.Kind != ChangePendingResolved || c.Project != e.project || c.Item != unit ||
		c.Ref != int64(pendingID) || c.By != eng || !c.At.Equal(resolvedAt) || len(c.Data) != 0 {
		t.Fatalf("pending-resolved change = %+v", c)
	}

	e.f.clock.Advance(time.Hour)
	baseline = e.lastSeq()
	dup := ptDecodeResolve(t, e.resolve("architect-a", map[string]any{
		"pending":    ptPendingIDValue(pendingID),
		"resolution": "use sqlite",
	}))
	if dup.ID != pendingID || !dup.ResolvedAt.Equal(resolvedAt) {
		t.Fatalf("duplicate resolve output = %+v, want original time %v", dup, resolvedAt)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("duplicate resolve appended changes up to %d, want %d", seq, baseline)
	}

	different := e.resolve("architect-a", map[string]any{
		"pending":    ptPendingIDValue(pendingID),
		"resolution": "use sqlite ",
	})
	detail := ptRequireError(t, different, apperr.AlreadyResolved)
	for _, want := range []string{"use sqlite", "engineer-1", "2026-01-02T11:05:05+08:00"} {
		if !strings.Contains(detail, want) {
			t.Errorf("already-resolved detail %q does not contain %q", detail, want)
		}
	}
	row := e.pendingRow(pendingID)
	if row.Resolution != "use sqlite" || row.ResolvedBy == nil || *row.ResolvedBy != eng ||
		row.ResolvedAt == nil || !row.ResolvedAt.Equal(resolvedAt) {
		t.Fatalf("stored resolved row = %+v", row)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("rejected resolve appended changes up to %d, want %d", seq, baseline)
	}
}

// TestResolveReturnsLocalTime checks first and repeated resolves return ResolvedAt in time.Local.
func TestResolveReturnsLocalTime(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	pendingID := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"kind": PendingDecision, "question": "q", "context": "c",
	})).ID
	ctx := withSession(context.Background(), "architect-a")

	first, err := e.f.svc.resolvePending(ctx, ledgerResolveInput{Pending: int64(pendingID), Resolution: "done"})
	if err != nil {
		t.Fatalf("resolvePending: %v", err)
	}
	if first.ResolvedAt.Location() != time.Local {
		t.Errorf("first ResolvedAt location = %v, want time.Local", first.ResolvedAt.Location())
	}
	repeated, err := e.f.svc.resolvePending(ctx, ledgerResolveInput{Pending: int64(pendingID), Resolution: "done"})
	if err != nil {
		t.Fatalf("repeated resolvePending: %v", err)
	}
	if repeated.ResolvedAt.Location() != time.Local {
		t.Errorf("repeated ResolvedAt location = %v, want time.Local", repeated.ResolvedAt.Location())
	}
	if !repeated.ResolvedAt.Equal(first.ResolvedAt) {
		t.Errorf("repeated ResolvedAt = %v, want %v", repeated.ResolvedAt, first.ResolvedAt)
	}
}

// TestPendingItemsOnEndedItemAndCrossProjectResolve checks ended items can raise pendings and another project's session can resolve them.
func TestPendingItemsOnEndedItemAndCrossProjectResolve(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	otherProject := e.f.external.addProject("other/lib")
	e.session("architect-a")
	otherEng := e.sessionIn("other-eng", otherProject)

	requireEnded := func(id ItemID) {
		t.Helper()
		var item Item
		err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
			var err error
			item, err = e.f.svc.Get(tx, id)
			return err
		})
		if err != nil {
			t.Fatalf("loading item %d: %v", id, err)
		}
		if !item.Ended {
			t.Fatalf("item %d has not ended", id)
		}
	}

	for _, tc := range []struct {
		name  string
		event Event
	}{
		{"landed", EventLanded},
		{"withdrawn", EventWithdrawn},
	} {
		item := e.item(KindUnit, 0, tc.name+" unit", 0)
		e.f.event(t, "architect-a", newEvent{Item: item, Event: tc.event})
		requireEnded(item)
		id := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
			"item": strconv.Itoa(int(item)), "kind": PendingBlocker,
			"question": "cleanup stuck after " + tc.name, "context": "cleanup",
		})).ID
		if p := e.pendings(Filter{Pending: id})[0]; p.Project != e.project || p.Item != item {
			t.Errorf("%s item pending = %+v, want project %d item %d", tc.name, p, e.project, item)
		}
	}

	active := e.item(KindUnit, 0, "active unit", 0)
	pendingID := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"item": strconv.Itoa(int(active)), "kind": PendingDecision,
		"question": "still open?", "context": "Need answer",
	})).ID
	e.f.event(t, "architect-a", newEvent{Item: active, Event: EventWithdrawn})
	requireEnded(active)

	found := false
	for _, p := range e.pendings(Filter{Unresolved: true}) {
		if p.ID == pendingID {
			found = true
			if p.Project != e.project || p.Item != active {
				t.Errorf("unresolved pending = %+v, want project %d item %d", p, e.project, active)
			}
		}
	}
	if !found {
		t.Fatalf("unresolved pendings do not list %d after its item ended", pendingID)
	}

	baseline := e.lastSeq()
	out := ptDecodeResolve(t, e.resolve("other-eng", map[string]any{
		"pending": ptPendingIDValue(pendingID), "resolution": "cleaned up",
	}))
	if out.ID != pendingID {
		t.Fatalf("resolve returned id %d, want %d", out.ID, pendingID)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 {
		t.Fatalf("changes after cross-project resolve = %d, want 1: %+v", len(changes), changes)
	}
	c := changes[0]
	if c.Kind != ChangePendingResolved || c.Project != e.project || c.Item != active ||
		c.Ref != int64(pendingID) || c.By != otherEng {
		t.Fatalf("cross-project pending-resolved change = %+v, want project %d item %d by %d",
			c, e.project, active, otherEng)
	}
	row := e.pendingRow(pendingID)
	if row.ProjectID != e.project || row.ItemID == nil || *row.ItemID != active ||
		row.ResolvedBy == nil || *row.ResolvedBy != otherEng {
		t.Fatalf("cross-project resolved row = %+v", row)
	}
}

// TestPendingDuplicateQueryUsesProjectIndex checks pending duplicate lookup uses the project unresolved index.
func TestPendingDuplicateQueryUsesProjectIndex(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	sid := e.session("architect-a")
	var rows []pendingRow
	stmt := pendingCandidates(e.f.db, e.project, sid).Session(&gorm.Session{DryRun: true}).Find(&rows).Statement
	query := "EXPLAIN QUERY PLAN " + stmt.SQL.String()
	var plans []struct {
		Detail string `gorm:"column:detail"`
	}
	if err := e.f.db.Raw(query, stmt.Vars...).Scan(&plans).Error; err != nil {
		t.Fatalf("explaining %q: %v", query, err)
	}
	var details []string
	found := false
	for _, plan := range plans {
		details = append(details, plan.Detail)
		if strings.Contains(plan.Detail, "SEARCH pending USING INDEX idx_pending_project_unresolved") {
			found = true
		}
	}
	if !found {
		t.Errorf("plan for %q = %v, want SEARCH pending USING INDEX idx_pending_project_unresolved", query, details)
	}
}

// TestResolveWhitespaceAndValidation checks ledger.resolve validates fields and compares results verbatim.
func TestResolveWhitespaceAndValidation(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	engineer := e.session("engineer-1")
	pendingID := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"kind": PendingBlocker, "question": "q", "context": "c",
	})).ID
	baseline := e.lastSeq()

	cases := []struct {
		name      string
		as        string
		args      any
		want      apperr.Code
		detailHas []string
	}{
		{
			name: "missing session comes before validation",
			as:   "nobody",
			args: map[string]any{},
			want: apperr.NotRegistered,
		},
		{
			name:      "missing pending",
			as:        "engineer-1",
			args:      map[string]any{"resolution": "x"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"pending"},
		},
		{
			name:      "negative pending",
			as:        "engineer-1",
			args:      map[string]any{"pending": -1, "resolution": "x"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"pending"},
		},
		{
			name:      "missing resolution",
			as:        "engineer-1",
			args:      map[string]any{"pending": ptPendingIDValue(pendingID)},
			want:      apperr.InvalidArgument,
			detailHas: []string{"resolution"},
		},
		{
			name:      "blank resolution",
			as:        "engineer-1",
			args:      map[string]any{"pending": ptPendingIDValue(pendingID), "resolution": " \n\t"},
			want:      apperr.InvalidArgument,
			detailHas: []string{"resolution"},
		},
		{
			name: "missing pending item",
			as:   "engineer-1",
			args: map[string]any{"pending": 9999, "resolution": "x"},
			want: apperr.NotFound,
		},
		{
			name: "unknown top-level field",
			as:   "engineer-1",
			args: json.RawMessage(fmt.Sprintf(`{"pending":%d,"resolution":"x","extra":1}`, pendingID)),
			want: apperr.InvalidArgument,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			detail := ptRequireError(t, e.resolve(tc.as, tc.args), tc.want)
			for _, want := range tc.detailHas {
				if !strings.Contains(detail, want) {
					t.Errorf("detail %q does not contain %q", detail, want)
				}
			}
		})
	}
	row := e.pendingRow(pendingID)
	if row.ResolvedAt != nil || row.Resolution != "" || row.ResolvedBy != nil {
		t.Fatalf("failed resolves changed pending row: %+v", row)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Fatalf("failed resolves appended changes up to %d, want %d", seq, baseline)
	}

	resolution := "  keep spaces \n"
	first := ptDecodeResolve(t, e.resolve("engineer-1", map[string]any{
		"pending":    ptPendingIDValue(pendingID),
		"resolution": resolution,
	}))
	p := e.pendings(Filter{Pending: pendingID})[0]
	if p.Resolution != resolution || p.ResolvedBy != engineer {
		t.Fatalf("stored resolution = %+v, want exact %q", p, resolution)
	}
	e.f.clock.Advance(time.Minute)
	dup := ptDecodeResolve(t, e.resolve("architect-a", map[string]any{
		"pending":    ptPendingIDValue(pendingID),
		"resolution": resolution,
	}))
	if dup.ID != first.ID || !dup.ResolvedAt.Equal(first.ResolvedAt) {
		t.Fatalf("duplicate exact resolution = %+v, want %+v", dup, first)
	}
	detail := ptRequireError(t, e.resolve("architect-a", map[string]any{
		"pending":    ptPendingIDValue(pendingID),
		"resolution": "keep spaces \n",
	}), apperr.AlreadyResolved)
	if !strings.Contains(detail, "keep spaces") {
		t.Errorf("detail %q does not name existing result", detail)
	}
}

// TestResolveConcurrentDifferentResults checks concurrent different resolutions let exactly one succeed.
func TestResolveConcurrentDifferentResults(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	e.session("engineer-1")
	pendingID := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"kind": PendingDecision, "question": "q", "context": "c",
	})).ID
	baseline := e.lastSeq()

	type outcome struct {
		as         string
		resolution string
		out        ledgerResolveOutput
		err        error
	}
	results := make(chan outcome, 2)
	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	for _, pair := range []struct{ as, resolution string }{
		{as: "architect-a", resolution: "yes"},
		{as: "engineer-1", resolution: "no"},
	} {
		pair := pair
		go func() {
			ready <- struct{}{}
			<-start
			out, err := e.f.svc.resolvePending(
				withSession(context.Background(), pair.as),
				ledgerResolveInput{Pending: int64(pendingID), Resolution: pair.resolution},
			)
			results <- outcome{as: pair.as, resolution: pair.resolution, out: out, err: err}
		}()
	}
	<-ready
	<-ready
	close(start)

	var success []outcome
	for i := 0; i < 2; i++ {
		o := <-results
		if o.err == nil {
			success = append(success, o)
			continue
		}
		var coded *apperr.Error
		if !errors.As(o.err, &coded) || coded.Code != apperr.AlreadyResolved {
			t.Fatalf("concurrent resolve as %s failed with %v, want already-resolved", o.as, o.err)
		}
	}
	if len(success) != 1 {
		t.Fatalf("concurrent resolves succeeded %d times, want 1", len(success))
	}
	winner := success[0]
	if winner.out.ID != int64(pendingID) || winner.out.ResolvedAt.IsZero() {
		t.Fatalf("winning resolve output = %+v", winner.out)
	}

	row := e.pendingRow(pendingID)
	if row.Resolution != winner.resolution {
		t.Fatalf("stored resolution = %q, want winner %q", row.Resolution, winner.resolution)
	}
	wantResolver := e.f.sessions.add(winner.as, e.project)
	if row.ResolvedBy == nil || *row.ResolvedBy != wantResolver {
		t.Fatalf("stored resolver = %v, want %d", row.ResolvedBy, wantResolver)
	}
	if row.ResolvedAt == nil || !row.ResolvedAt.Equal(winner.out.ResolvedAt) {
		t.Fatalf("stored resolved_at = %v, want %v", row.ResolvedAt, winner.out.ResolvedAt)
	}

	changes := e.changes(baseline)
	if len(changes) != 1 || changes[0].Kind != ChangePendingResolved ||
		changes[0].By != wantResolver || changes[0].Ref != int64(pendingID) {
		t.Fatalf("changes after concurrent resolves = %+v", changes)
	}
}

// TestRaiseFailEachWrite checks ledger.raise leaves one pending and change after failing each write.
func TestRaiseFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	arch := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	args := map[string]any{
		"item":     strconv.Itoa(int(unit)),
		"kind":     PendingDecision,
		"question": "q",
		"context":  "c",
		"options":  []string{"a", "b"},
	}
	baseline := e.lastSeq()
	do := func() error {
		res := e.f.call(t, "architect-a", "raise", args)
		if res.Status < 200 || res.Status >= 300 {
			return fmt.Errorf("raise status %d code %q", res.Status, res.Code)
		}
		return nil
	}
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

	var rows []pendingRow
	if err := e.f.db.Find(&rows).Error; err != nil {
		t.Fatalf("loading pending rows: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("pending rows after FailEachWrite = %d, want 1", len(rows))
	}
	if rows[0].Kind != PendingDecision || rows[0].Question != "q" || rows[0].Context != "c" ||
		rows[0].ItemID == nil || *rows[0].ItemID != unit || rows[0].RaisedBy == nil || *rows[0].RaisedBy != arch {
		t.Fatalf("stored pending after FailEachWrite = %+v", rows[0])
	}
	changes := e.changes(baseline)
	if len(changes) != 1 || changes[0].Kind != ChangePendingRaised || changes[0].Ref != int64(rows[0].ID) {
		t.Fatalf("changes after FailEachWrite = %+v", changes)
	}
}

// TestResolveFailEachWrite checks ledger.resolve leaves one result and change after failing each write.
func TestResolveFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	engineer := e.session("engineer-1")
	pendingID := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"kind": PendingDecision, "question": "q", "context": "c",
	})).ID
	baseline := e.lastSeq()
	args := map[string]any{
		"pending":    ptPendingIDValue(pendingID),
		"resolution": "done",
	}
	do := func() error {
		res := e.f.call(t, "engineer-1", "resolve", args)
		if res.Status < 200 || res.Status >= 300 {
			return fmt.Errorf("resolve status %d code %q", res.Status, res.Code)
		}
		return nil
	}
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

	row := e.pendingRow(pendingID)
	if row.Resolution != "done" || row.ResolvedAt == nil || row.ResolvedBy == nil || *row.ResolvedBy != engineer {
		t.Fatalf("stored resolved row after FailEachWrite = %+v", row)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 || changes[0].Kind != ChangePendingResolved ||
		changes[0].Ref != int64(pendingID) || changes[0].By != engineer {
		t.Fatalf("changes after FailEachWrite = %+v", changes)
	}
}

// TestPendingChangesItemAndNoItem checks pending changes carry the pending's item or zero.
func TestPendingChangesItemAndNoItem(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	arch := e.session("architect-a")
	eng := e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	base := e.f.clock.Now()
	baseline := e.lastSeq()

	withItem := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"item": strconv.Itoa(int(unit)), "kind": PendingDecision, "question": "q1", "context": "c",
	})).ID
	e.f.clock.Advance(time.Minute)
	resolveTime := e.f.clock.Now()
	ptDecodeResolve(t, e.resolve("engineer-1", map[string]any{
		"pending": ptPendingIDValue(withItem), "resolution": "done",
	}))

	e.f.clock.Advance(time.Minute)
	noItemTime := e.f.clock.Now()
	withoutItem := ptDecodeRaise(t, e.raise("architect-a", map[string]any{
		"kind": PendingBlocker, "question": "q2", "context": "c",
	})).ID
	e.f.clock.Advance(time.Minute)
	noItemResolvedTime := e.f.clock.Now()
	ptDecodeResolve(t, e.resolve("architect-a", map[string]any{
		"pending": ptPendingIDValue(withoutItem), "resolution": "resolved",
	}))

	changes := e.changes(baseline)
	if len(changes) != 4 {
		t.Fatalf("change count = %d, want 4: %+v", len(changes), changes)
	}
	want := []struct {
		kind string
		id   PendingID
		item ItemID
		by   session.SessionID
		at   time.Time
	}{
		{kind: ChangePendingRaised, id: withItem, item: unit, by: arch, at: base},
		{kind: ChangePendingResolved, id: withItem, item: unit, by: eng, at: resolveTime},
		{kind: ChangePendingRaised, id: withoutItem, item: 0, by: arch, at: noItemTime},
		{kind: ChangePendingResolved, id: withoutItem, item: 0, by: arch, at: noItemResolvedTime},
	}
	for i, wantChange := range want {
		c := changes[i]
		if c.Kind != wantChange.kind || c.Project != e.project || c.Item != wantChange.item ||
			c.Ref != int64(wantChange.id) || c.By != wantChange.by || !c.At.Equal(wantChange.at) || len(c.Data) != 0 {
			t.Errorf("change %d = %+v, want %s ref %d item %d by %d at %v",
				i, c, wantChange.kind, wantChange.id, wantChange.item, wantChange.by, wantChange.at)
		}
	}
}

// TestPendingsFilters checks Pendings filters by unresolved, pending, project, item, and Since.
func TestPendingsFilters(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	otherProject := e.f.external.addProject("other/lib")
	e.session("architect-a")
	e.session("engineer-1")
	e.sessionIn("other-a", otherProject)
	item1 := e.item(KindUnit, 0, "item1", 1)
	item2 := e.item(KindUnit, 0, "item2", 2)
	itemOther := e.itemIn(otherProject, KindUnit, 0, "other item", 3)

	raise := func(as, project string, item ItemID, question string) PendingID {
		t.Helper()
		args := map[string]any{"kind": PendingDecision, "question": question, "context": "c"}
		if item != 0 {
			args["item"] = strconv.Itoa(int(item))
		}
		if project != "" {
			args["project"] = project
		}
		return ptDecodeRaise(t, e.raise(as, args)).ID
	}
	p1 := raise("architect-a", "", item1, "p1")
	e.f.clock.Advance(time.Minute)
	t1 := e.f.clock.Now()
	p2 := raise("architect-a", "", item1, "p2")
	e.f.clock.Advance(time.Minute)
	ptDecodeResolve(t, e.resolve("engineer-1", map[string]any{"pending": ptPendingIDValue(p2), "resolution": "done"}))
	e.f.clock.Advance(time.Minute)
	t3 := e.f.clock.Now()
	p3 := raise("architect-a", "", item2, "p3")
	e.f.clock.Advance(time.Minute)
	argsP4 := map[string]any{"kind": PendingBlocker, "question": "p4", "context": "c"}
	p4 := ptDecodeRaise(t, e.raise("architect-a", argsP4)).ID
	e.f.clock.Advance(time.Minute)
	ptDecodeResolve(t, e.resolve("architect-a", map[string]any{"pending": ptPendingIDValue(p4), "resolution": "done"}))
	e.f.clock.Advance(time.Minute)
	t6 := e.f.clock.Now()
	p5 := raise("other-a", "other/lib", itemOther, "p5")

	all := e.pendings(Filter{})
	ptCheckPendingIDs(t, all, []PendingID{p1, p2, p3, p4, p5})

	ptCheckPendingIDs(t, e.pendings(Filter{Project: e.project}), []PendingID{p1, p2, p3, p4})
	ptCheckPendingIDs(t, e.pendings(Filter{Project: otherProject}), []PendingID{p5})
	ptCheckPendingIDs(t, e.pendings(Filter{Item: item1}), []PendingID{p1, p2})
	ptCheckPendingIDs(t, e.pendings(Filter{Item: item2}), []PendingID{p3})
	ptCheckPendingIDs(t, e.pendings(Filter{Item: itemOther}), []PendingID{p5})
	ptCheckPendingIDs(t, e.pendings(Filter{Unresolved: true}), []PendingID{p1, p3, p5})
	ptCheckPendingIDs(t, e.pendings(Filter{Pending: p2}), []PendingID{p2})
	ptCheckPendingIDs(t, e.pendings(Filter{Pending: p2, Unresolved: true}), []PendingID{})

	ptCheckPendingIDs(t, e.pendings(Filter{Since: t1}), []PendingID{p2, p3, p4, p5})
	ptCheckPendingIDs(t, e.pendings(Filter{Since: t1.In(time.FixedZone("UTC+2", 2*60*60))}), []PendingID{p2, p3, p4, p5})
	ptCheckPendingIDs(t, e.pendings(Filter{Since: t1.Add(time.Minute)}), []PendingID{p3, p4, p5})
	ptCheckPendingIDs(t, e.pendings(Filter{Since: t6}), []PendingID{p5})
	ptCheckPendingIDs(t, e.pendings(Filter{Since: t6.Add(time.Minute)}), []PendingID{})
	ptCheckPendingIDs(t, e.pendings(Filter{Project: e.project, Since: t3, Unresolved: true}), []PendingID{p3})

	ignored := Filter{
		Project:    e.project,
		Kinds:      []Kind{KindTask},
		Parent:     ItemID(999),
		Ended:      ptBoolPtr(true),
		EndedSince: t6.Add(time.Hour),
		Owner:      session.SessionID(999),
		Assignee:   session.SessionID(999),
		MetricName: "absent",
	}
	ptCheckPendingIDs(t, e.pendings(ignored), []PendingID{p1, p2, p3, p4})

	empty := e.pendings(Filter{Pending: 9999})
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty pendings = %#v, want empty non-nil slice", empty)
	}
}

// TestPendingSpans checks PendingSpans merges overlapping, adjacent, and contained intervals and clips at since.
func TestPendingSpans(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	at := func(minutes int) time.Time {
		return t0.Add(time.Duration(minutes) * time.Minute)
	}
	type row struct {
		raise   time.Time
		resolve time.Time
	}
	cases := []struct {
		name  string
		rows  []row
		since time.Time
		want  []Span
	}{
		{
			name:  "overlapping intervals merge",
			rows:  []row{{at(1), at(4)}, {at(2), at(5)}},
			since: t0,
			want:  []Span{{From: at(1), To: at(5)}},
		},
		{
			name:  "adjacent intervals merge",
			rows:  []row{{at(1), at(2)}, {at(2), at(3)}},
			since: t0,
			want:  []Span{{From: at(1), To: at(3)}},
		},
		{
			name:  "contained interval merges",
			rows:  []row{{at(1), at(6)}, {at(2), at(3)}},
			since: t0,
			want:  []Span{{From: at(1), To: at(6)}},
		},
		{
			name:  "unresolved interval stays open",
			rows:  []row{{at(1), at(2)}, {at(3), time.Time{}}},
			since: t0,
			want:  []Span{{From: at(1), To: at(2)}, {From: at(3)}},
		},
		{
			name:  "unresolved interval absorbs later intervals",
			rows:  []row{{at(1), time.Time{}}, {at(2), at(3)}},
			since: t0,
			want:  []Span{{From: at(1)}},
		},
		{
			name:  "several unresolved intervals merge into open span",
			rows:  []row{{at(1), at(2)}, {at(3), time.Time{}}, {at(4), time.Time{}}},
			since: t0,
			want:  []Span{{From: at(1), To: at(2)}, {From: at(3)}},
		},
		{
			name:  "unsorted rows are ordered",
			rows:  []row{{at(5), time.Time{}}, {at(1), at(2)}},
			since: t0,
			want:  []Span{{From: at(1), To: at(2)}, {From: at(5)}},
		},
		{
			name:  "clipped at since",
			rows:  []row{{at(1), at(4)}, {at(5), time.Time{}}},
			since: at(2),
			want:  []Span{{From: at(2), To: at(4)}, {From: at(5)}},
		},
		{
			name:  "unresolved clipped at since",
			rows:  []row{{at(1), time.Time{}}},
			since: at(2),
			want:  []Span{{From: at(2)}},
		},
		{
			name:  "resolved exactly at since gives no span",
			rows:  []row{{at(1), at(2)}},
			since: at(2),
			want:  nil,
		},
		{
			name:  "resolved before since gives no span",
			rows:  []row{{at(1), at(2)}},
			since: at(3),
			want:  nil,
		},
		{
			name:  "raised at since stays open",
			rows:  []row{{at(2), time.Time{}}},
			since: at(2),
			want:  []Span{{From: at(2)}},
		},
		{
			name:  "zero length interval is omitted",
			rows:  []row{{at(2), at(2)}},
			since: t0,
			want:  nil,
		},
		{
			name:  "resolved before raised gives no span",
			rows:  []row{{at(3), at(1)}},
			since: t0,
			want:  nil,
		},
		{
			name:  "resolved before raised does not disturb normal span",
			rows:  []row{{at(3), at(1)}, {at(4), at(6)}},
			since: t0,
			want:  []Span{{From: at(4), To: at(6)}},
		},
		{
			name:  "touching at boundary merges with unresolved",
			rows:  []row{{at(1), at(2)}, {at(2), time.Time{}}},
			since: t0,
			want:  []Span{{From: at(1)}},
		},
		{
			name:  "zero since includes earlier intervals",
			rows:  []row{{at(1), at(2)}},
			since: time.Time{},
			want:  []Span{{From: at(1), To: at(2)}},
		},
		{
			name:  "no pending rows",
			rows:  nil,
			since: t0,
			want:  nil,
		},
	}
	e := newPTEnv(t)
	other := e.item(KindUnit, 0, "other item", 0)
	e.insertPendingAt(other, at(0), time.Time{}, "other item pending")
	e.insertPendingAt(0, at(0), time.Time{}, "unattached pending")
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := e.item(KindUnit, 0, fmt.Sprintf("item-%d", i), 0)
			for _, r := range tc.rows {
				e.insertPendingAt(item, r.raise, r.resolve, "q")
			}
			got := e.pendingSpans(item, tc.since)
			ptCheckSpans(t, got, tc.want)
		})
	}

	t.Run("missing item", func(t *testing.T) {
		_, err := e.pendingSpansErr(ItemID(9999), t0)
		var coded *apperr.Error
		if !errors.As(err, &coded) || coded.Code != apperr.NotFound {
			t.Fatalf("PendingSpans missing item error = %v, want not-found", err)
		}
	})
}

// TestPendingSpansOnlyOwnPendingItems checks PendingSpans ignores pending items of parent and child items.
func TestPendingSpansOnlyOwnPendingItems(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	at := func(minutes int) time.Time {
		return t0.Add(time.Duration(minutes) * time.Minute)
	}
	e := newPTEnv(t)
	task := e.item(KindTask, 0, "task", 0)
	unit := e.item(KindUnit, task, "unit", 0)
	work := e.item(KindWorkItem, unit, "work item", 0)
	e.insertPendingAt(task, at(1), at(2), "task question")
	e.insertPendingAt(unit, at(3), at(4), "unit question")
	e.insertPendingAt(work, at(5), at(6), "work item question")

	cases := []struct {
		name string
		item ItemID
		want []Span
	}{
		{"task", task, []Span{{From: at(1), To: at(2)}}},
		{"unit", unit, []Span{{From: at(3), To: at(4)}}},
		{"work item", work, []Span{{From: at(5), To: at(6)}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ptCheckSpans(t, e.pendingSpans(tc.item, t0), tc.want)
		})
	}
}
