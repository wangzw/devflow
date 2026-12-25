package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var sqOptions = []string{
	"It will come back",
	"It will not come back; hand its work over to engineer-2",
}

func sqQuestion(asked session.SessionID, project external.ProjectID) SessionQuestion {
	return SessionQuestion{
		Session:  asked,
		Project:  project,
		Question: "Session engineer-1 has not called devflow since 2026-01-02T03:34:05Z and is marked offline. Will it come back?",
		Context:  "Last call: 2026-01-02T03:04:05Z. Open units: 1 as assignee.",
		Options:  sqOptions,
	}
}

func (e *ptEnv) pendingsAbout(asked session.SessionID, f Filter) []Pending {
	e.t.Helper()
	var out []Pending
	for _, p := range e.pendings(f) {
		if p.Session == asked {
			out = append(out, p)
		}
	}
	return out
}

func (e *ptEnv) raiseQuestionErr(q SessionQuestion) (PendingID, func(), error) {
	var id PendingID
	var afterCommit func()
	err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		id, afterCommit, err = e.f.svc.RaiseSessionQuestion(tx, q)
		return err
	})
	return id, afterCommit, err
}

func (e *ptEnv) raiseQuestion(q SessionQuestion) (PendingID, func()) {
	e.t.Helper()
	id, afterCommit, err := e.raiseQuestionErr(q)
	if err != nil {
		e.t.Fatalf("raising session question: %v", err)
	}
	if afterCommit == nil {
		e.t.Fatal("RaiseSessionQuestion returned a nil after-commit function")
	}
	return id, afterCommit
}

func (e *ptEnv) resolveQuestionErr(id PendingID, resolution string) (func(), error) {
	var afterCommit func()
	err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		afterCommit, err = e.f.svc.ResolveSessionQuestion(tx, id, resolution)
		return err
	})
	return afterCommit, err
}

func (e *ptEnv) resolveQuestion(id PendingID, resolution string) func() {
	e.t.Helper()
	afterCommit, err := e.resolveQuestionErr(id, resolution)
	if err != nil {
		e.t.Fatalf("resolving session question %d: %v", id, err)
	}
	if afterCommit == nil {
		e.t.Fatal("ResolveSessionQuestion returned a nil after-commit function")
	}
	return afterCommit
}

func (e *ptEnv) showPending(as string, id PendingID) ledgerPending {
	e.t.Helper()
	res := e.f.call(e.t, as, "ledger.show", map[string]string{})
	ptRequireOK(e.t, res)
	var out ledgerShowOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.show %s: %v", res.Body, err)
	}
	for _, p := range out.Pendings {
		if p.ID == int64(id) {
			return p
		}
	}
	e.t.Fatalf("ledger.show pendings = %+v, want pending %d", out.Pendings, id)
	return ledgerPending{}
}

func (e *ptEnv) showPendingKeys(as string, id PendingID) map[string]json.RawMessage {
	e.t.Helper()
	res := e.f.call(e.t, as, "ledger.show", map[string]string{})
	ptRequireOK(e.t, res)
	var out struct {
		Pendings []map[string]json.RawMessage `json:"pendings"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.show %s: %v", res.Body, err)
	}
	for _, p := range out.Pendings {
		if string(p["id"]) == string(mustJSON(e.t, id)) {
			return p
		}
	}
	e.t.Fatalf("ledger.show has no pending %d: %s", id, res.Body)
	return nil
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encoding %v: %v", v, err)
	}
	return data
}

func sqWoken(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// TestSessionQuestionRaise checks a raised question is an unattached decision
// recorded under the service about the session, appends a pending-raised change,
// wakes subscribers only through the after-commit function, and is listed by
// Pendings and the project overview of ledger.show with the session's name.
func TestSessionQuestionRaise(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	eng := e.session("engineer-1")
	baseline := e.lastSeq()
	raisedAt := e.f.clock.Now()
	wake := e.f.svc.Subscribe()

	q := sqQuestion(eng, e.project)
	id, afterCommit := e.raiseQuestion(q)
	if sqWoken(wake) {
		t.Fatal("raising woke subscribers before the after-commit function ran")
	}
	afterCommit()
	if !sqWoken(wake) {
		t.Fatal("after-commit function did not wake subscribers")
	}

	row := e.pendingRow(id)
	if row.RaisedBy != nil || row.Kind != PendingDecision || row.ItemID != nil ||
		row.SessionID == nil || *row.SessionID != eng || row.ProjectID != e.project ||
		row.Question != q.Question || row.Context != q.Context || row.Recommendation != "" ||
		!row.RaisedAt.Equal(raisedAt) || row.ResolvedAt != nil || row.ResolvedBy != nil {
		t.Errorf("stored question = %+v", row)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 || changes[0].Kind != ChangePendingRaised || changes[0].Ref != int64(id) ||
		changes[0].Project != e.project || changes[0].Item != 0 || changes[0].By != 0 ||
		!changes[0].At.Equal(raisedAt) {
		t.Errorf("changes = %+v, want one pending-raised for %d by the service", changes, id)
	}

	got := e.pendingsAbout(eng, Filter{})
	ptCheckPendingIDs(t, got, []PendingID{id})
	if got[0].Session != eng || got[0].RaisedBy != 0 || got[0].Item != 0 || !slices.Equal(got[0].Options, sqOptions) {
		t.Errorf("Pendings = %+v", got[0])
	}

	p := e.showPending("architect-a", id)
	if p.Session != "engineer-1" || p.By != "service" || p.Item != nil || p.Kind != PendingDecision ||
		p.Question != q.Question || p.Context != q.Context || !slices.Equal(p.Options, sqOptions) ||
		p.Recommendation != "" || p.Resolution != nil || p.ResolvedBy != nil || p.ResolvedAt != nil {
		t.Errorf("ledger.show pending = %+v", p)
	}
}

// TestSessionQuestionOneOpenPerSession checks a session has at most one
// unresolved question: raising again returns it, the partial unique index
// refuses a second unresolved row, and a resolved question does not block a new
// one.
func TestSessionQuestionOneOpenPerSession(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	eng := e.session("engineer-1")
	other := e.session("engineer-2")
	first, _ := e.raiseQuestion(sqQuestion(eng, e.project))

	baseline := e.lastSeq()
	count := e.pendingCount()
	wake := e.f.svc.Subscribe()
	changed := sqQuestion(eng, e.project)
	changed.Question = "A different question about engineer-1"
	again, afterCommit := e.raiseQuestion(changed)
	afterCommit()
	if again != first {
		t.Errorf("second raise = %d, want the open question %d", again, first)
	}
	if got := e.pendingCount(); got != count {
		t.Errorf("pending count = %d, want %d", got, count)
	}
	if changes := e.changes(baseline); len(changes) != 0 {
		t.Errorf("changes = %+v, want none", changes)
	}
	if sqWoken(wake) {
		t.Error("returning the open question woke subscribers")
	}

	err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		asked := eng
		return tx.Create(&pendingRow{
			ProjectID: e.project, Kind: PendingDecision, Question: "direct", RaisedAt: e.f.clock.Now(), SessionID: &asked,
		}).Error
	})
	if err == nil || !strings.Contains(err.Error(), "UNIQUE") {
		t.Errorf("inserting a second open question = %v, want a UNIQUE constraint error", err)
	}

	otherID, _ := e.raiseQuestion(sqQuestion(other, e.project))
	if otherID == first {
		t.Errorf("question about another session reused %d", first)
	}

	e.resolveQuestion(first, "engineer-1 called devflow again")()
	next, _ := e.raiseQuestion(sqQuestion(eng, e.project))
	if next == first {
		t.Fatalf("raise after resolving reused %d", first)
	}
	ptCheckPendingIDs(t, e.pendingsAbout(eng, Filter{}), []PendingID{first, next})
	ptCheckPendingIDs(t, e.pendingsAbout(eng, Filter{Unresolved: true}), []PendingID{next})
}

// TestSessionQuestionResolve checks resolving records the result under the
// service, appends a pending-resolved change, leaves an existing result
// unchanged, and that a session's later ledger.resolve gets already-resolved
// for another answer and the original result for the same answer.
func TestSessionQuestionResolve(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	eng := e.session("engineer-1")
	id, _ := e.raiseQuestion(sqQuestion(eng, e.project))
	e.f.clock.Advance(time.Minute)
	resolvedAt := e.f.clock.Now()
	baseline := e.lastSeq()
	wake := e.f.svc.Subscribe()

	const resolution = "engineer-1 called devflow again at 2026-01-02T03:05:05Z; no answer needed"
	afterCommit := e.resolveQuestion(id, resolution)
	if sqWoken(wake) {
		t.Fatal("resolving woke subscribers before the after-commit function ran")
	}
	afterCommit()
	if !sqWoken(wake) {
		t.Fatal("after-commit function did not wake subscribers")
	}

	row := e.pendingRow(id)
	if row.Resolution != resolution || row.ResolvedBy != nil || row.ResolvedAt == nil || !row.ResolvedAt.Equal(resolvedAt) {
		t.Errorf("resolved question = %+v", row)
	}
	changes := e.changes(baseline)
	if len(changes) != 1 || changes[0].Kind != ChangePendingResolved || changes[0].Ref != int64(id) ||
		changes[0].Project != e.project || changes[0].Item != 0 || changes[0].By != 0 ||
		!changes[0].At.Equal(resolvedAt) {
		t.Errorf("changes = %+v, want one pending-resolved for %d by the service", changes, id)
	}
	p := e.showPending("architect-a", id)
	if p.Resolution == nil || *p.Resolution != resolution || p.ResolvedBy == nil || *p.ResolvedBy != "service" ||
		p.ResolvedAt == nil || !p.ResolvedAt.Equal(resolvedAt) {
		t.Errorf("ledger.show resolved pending = %+v", p)
	}

	e.f.clock.Advance(time.Minute)
	baseline = e.lastSeq()
	e.resolveQuestion(id, "another result")()
	if again := e.pendingRow(id); again.Resolution != resolution || !again.ResolvedAt.Equal(resolvedAt) {
		t.Errorf("question after a second resolve = %+v, want it unchanged", again)
	}
	if changes := e.changes(baseline); len(changes) != 0 {
		t.Errorf("changes after a second resolve = %+v, want none", changes)
	}

	detail := ptRequireError(t, e.resolve("architect-a", map[string]any{
		"pending": ptPendingIDValue(id), "resolution": "It will come back",
	}), apperr.AlreadyResolved)
	if !strings.Contains(detail, "service") {
		t.Errorf("already-resolved detail = %q, want it to name the service", detail)
	}
	same := ptDecodeResolve(t, e.resolve("architect-a", map[string]any{
		"pending": ptPendingIDValue(id), "resolution": resolution,
	}))
	if same.ID != id || !same.ResolvedAt.Equal(resolvedAt) {
		t.Errorf("ledger.resolve with the same result = %+v, want %d at %v", same, id, resolvedAt)
	}
}

// TestSessionQuestionResolvedBySessionFirst checks ResolveSessionQuestion leaves
// a question that a session already resolved with ledger.resolve unchanged.
func TestSessionQuestionResolvedBySessionFirst(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	arch := e.session("architect-a")
	eng := e.session("engineer-1")
	id, _ := e.raiseQuestion(sqQuestion(eng, e.project))
	e.f.clock.Advance(time.Minute)
	answered := ptDecodeResolve(t, e.resolve("architect-a", map[string]any{
		"pending": ptPendingIDValue(id), "resolution": "It will come back",
	}))

	e.f.clock.Advance(time.Minute)
	baseline := e.lastSeq()
	e.resolveQuestion(id, "engineer-1 called devflow again")()
	row := e.pendingRow(id)
	if row.Resolution != "It will come back" || row.ResolvedBy == nil || *row.ResolvedBy != arch ||
		row.ResolvedAt == nil || !row.ResolvedAt.Equal(answered.ResolvedAt) {
		t.Errorf("question = %+v, want the session's answer unchanged", row)
	}
	if changes := e.changes(baseline); len(changes) != 0 {
		t.Errorf("changes = %+v, want none", changes)
	}
	if p := e.showPending("architect-a", id); p.ResolvedBy == nil || *p.ResolvedBy != "architect-a" {
		t.Errorf("ledger.show resolved_by = %v, want architect-a", p.ResolvedBy)
	}
}

// TestSessionQuestionLeavesSessionPendings checks pending items raised with
// ledger.raise keep their duplicate rule and show no session field, are not
// selected by the session filter, and cannot be resolved by
// ResolveSessionQuestion.
func TestSessionQuestionLeavesSessionPendings(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	eng := e.session("engineer-1")
	args := map[string]any{"kind": PendingDecision, "question": "q", "context": "c", "options": sqOptions}
	toolID := ptDecodeRaise(t, e.raise("architect-a", args)).ID

	asked, _ := e.raiseQuestion(SessionQuestion{Session: eng, Project: e.project, Question: "q", Context: "c", Options: sqOptions})
	if asked == toolID {
		t.Fatalf("session question reused pending %d raised with ledger.raise", toolID)
	}
	if again := ptDecodeRaise(t, e.raise("architect-a", args)).ID; again != toolID {
		t.Errorf("repeated ledger.raise = %d, want %d", again, toolID)
	}
	if got := e.pendings(Filter{Pending: toolID}); len(got) != 1 || got[0].Session != 0 {
		t.Errorf("pending raised with ledger.raise = %+v, want no session", got)
	}
	ptCheckPendingIDs(t, e.pendingsAbout(eng, Filter{}), []PendingID{asked})

	if keys := e.showPendingKeys("architect-a", toolID); keys["session"] != nil {
		t.Errorf("ledger.show pending %d has session %s, want it omitted", toolID, keys["session"])
	}
	if keys := e.showPendingKeys("architect-a", asked); string(keys["session"]) != `"engineer-1"` {
		t.Errorf("ledger.show question session = %s, want engineer-1", keys["session"])
	}

	_, err := e.resolveQuestionErr(toolID, "done")
	if code, _ := apperr.CodeOf(err); code != apperr.InvalidArgument {
		t.Errorf("resolving a ledger.raise pending = %v, want invalid-argument", err)
	}
	if row := e.pendingRow(toolID); row.ResolvedAt != nil {
		t.Errorf("ledger.raise pending after refused resolve = %+v, want unresolved", row)
	}
}

// TestSessionQuestionValidation checks invalid questions and results are
// refused without writing anything.
func TestSessionQuestionValidation(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	eng := e.session("engineer-1")
	valid := sqQuestion(eng, e.project)
	cases := map[string]func(*SessionQuestion){
		"no session":   func(q *SessionQuestion) { q.Session = 0 },
		"no project":   func(q *SessionQuestion) { q.Project = 0 },
		"blank":        func(q *SessionQuestion) { q.Question = " " },
		"no context":   func(q *SessionQuestion) { q.Context = "" },
		"blank option": func(q *SessionQuestion) { q.Options = []string{"It will come back", "\t"} },
	}
	baseline := e.lastSeq()
	for name, mutate := range cases {
		q := valid
		mutate(&q)
		_, afterCommit, err := e.raiseQuestionErr(q)
		if code, _ := apperr.CodeOf(err); code != apperr.InvalidArgument {
			t.Errorf("%s: error = %v, want invalid-argument", name, err)
		}
		if afterCommit == nil {
			t.Errorf("%s: after-commit function is nil", name)
		}
	}
	if count := e.pendingCount(); count != 0 {
		t.Errorf("pending count = %d, want 0", count)
	}
	if changes := e.changes(baseline); len(changes) != 0 {
		t.Errorf("changes after refused raises = %+v, want none", changes)
	}

	id, _ := e.raiseQuestion(valid)
	baseline = e.lastSeq()
	if _, err := e.resolveQuestionErr(id, " "); err == nil {
		t.Error("blank resolution was accepted")
	} else if code, _ := apperr.CodeOf(err); code != apperr.InvalidArgument {
		t.Errorf("blank resolution error = %v, want invalid-argument", err)
	}
	if _, err := e.resolveQuestionErr(id+100, "done"); err == nil {
		t.Error("resolving a missing pending item succeeded")
	} else if code, _ := apperr.CodeOf(err); code != apperr.NotFound {
		t.Errorf("missing pending item error = %v, want not-found", err)
	}
	if row := e.pendingRow(id); row.ResolvedAt != nil {
		t.Errorf("question after refused resolves = %+v, want unresolved", row)
	}
	if changes := e.changes(baseline); len(changes) != 0 {
		t.Errorf("changes after refused resolves = %+v, want none", changes)
	}
}

// TestSessionQuestionMigrationUpgrade checks upgrading a 0010 database applies
// 0011, keeps existing pending items without a session and creates the partial
// unique index.
func TestSessionQuestionMigrationUpgrade(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openMigrationsAt(t, path, ledgerMigrationsThrough(t, "0010_event_changes.sql"))
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := old.Exec(`INSERT INTO pending (id, project_id, kind, question, raised_at, raised_by) VALUES (5, 7, 'decision', 'legacy', ?, 3)`, at).Error; err != nil {
		t.Fatalf("seeding pending: %v", err)
	}
	closeOld()

	db, _ := openMigrationsAt(t, path, Module(Options{Clock: testclock.New(at)}))
	applied := metricsAppliedMigrations(t, db)
	if len(applied) == 0 || applied[len(applied)-1] != "0011_pending_session.sql" {
		t.Fatalf("applied migrations = %v, want 0011_pending_session.sql last", applied)
	}
	var got []Pending
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		var err error
		got, err = newService(db, nil, nil, testclock.New(at)).Pendings(tx, Filter{})
		return err
	}); err != nil {
		t.Fatalf("reading pendings: %v", err)
	}
	if len(got) != 1 || got[0].ID != 5 || got[0].Question != "legacy" || got[0].RaisedBy != 3 || got[0].Session != 0 {
		t.Errorf("upgraded pendings = %+v, want the legacy pending without a session", got)
	}
	var index string
	if err := db.Raw(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_pending_session_unresolved'`).Scan(&index).Error; err != nil {
		t.Fatalf("reading index: %v", err)
	}
	if !strings.Contains(index, "UNIQUE") || !strings.Contains(index, "session_id IS NOT NULL") || !strings.Contains(index, "resolved_at IS NULL") {
		t.Errorf("index sql = %q, want a unique index on open questions about a session", index)
	}
}

// TestSessionQuestionOpenAPI checks the ledger.show fragment describes the
// optional session field of a pending item.
func TestSessionQuestionOpenAPI(t *testing.T) {
	t.Parallel()
	onDisk, err := os.ReadFile(filepath.Join("openapi", "ledger_show.json"))
	if err != nil {
		t.Fatalf("reading ledger_show.json: %v", err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any `json:"properties"`
				Required   []string                  `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(onDisk, &doc); err != nil {
		t.Fatalf("decoding ledger_show.json: %v", err)
	}
	schema := doc.Components.Schemas["ledgerPending"]
	prop, ok := schema.Properties["session"]
	if !ok {
		t.Fatal("ledgerPending has no session property")
	}
	if typ, _ := prop["type"].(string); typ != "string" {
		t.Errorf("ledgerPending.session type = %v, want string", prop["type"])
	}
	if desc, _ := prop["description"].(string); desc == "" {
		t.Error("ledgerPending.session has no description")
	}
	if slices.Contains(schema.Required, "session") {
		t.Error("ledgerPending requires session, but pending items raised by sessions omit it")
	}
}
