package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

var rrSeeds = []int64{1, 2, 3}

const (
	rrWarmupSteps = 14
	rrDeckCycles  = 1
)

var rrCoverageEvents = []Event{
	EventDispatched,
	EventReplanned,
	EventStarted,
	EventReturned,
	EventSubmitted,
	EventApproved,
	EventBoarded,
	EventUnboarded,
	EventLanded,
	EventCompleted,
	EventWithdrawn,
	EventReopened,
}

var rrFullCommits = []string{
	strings.Repeat("a1", 20),
	strings.Repeat("b2", 20),
	strings.Repeat("c3", 20),
	strings.Repeat("d4", 20),
}

var (
	rrRejectCommit  = strings.Repeat("e5", 20)
	rrMissingCommit = strings.Repeat("f6", 20)
	rrUnknownCommit = strings.Repeat("f7", 20)
)

func rrCommitParent(sha string) string {
	for i, full := range rrFullCommits[1:] {
		if sha == full {
			return rrFullCommits[i]
		}
	}
	return ""
}

func rrCommitIndex(sha string) int {
	for i, full := range rrFullCommits {
		if sha == full {
			return i
		}
	}
	return -1
}

type rrActionKind int

const (
	rrActCreateNew rrActionKind = iota
	rrActCreateBatch
	rrActCreateDuplicate
	rrActCreateInvalid
	rrActUpdateValid
	rrActUpdateInvalid
	rrActRecordValid
	rrActRecordOutOfOrder
	rrActRecordBackfill
	rrActRecordDuplicate
	rrActRecordBatch
	rrActRecordInvalid
	rrActDeleteValid
	rrActDeleteDuplicate
	rrActDeleteInvalid
	rrActCount
)

func rrActionKindName(k rrActionKind) string {
	switch k {
	case rrActCreateNew:
		return "create-new"
	case rrActCreateBatch:
		return "create-batch"
	case rrActCreateDuplicate:
		return "create-duplicate"
	case rrActCreateInvalid:
		return "create-invalid"
	case rrActUpdateValid:
		return "update-valid"
	case rrActUpdateInvalid:
		return "update-invalid"
	case rrActRecordValid:
		return "record-valid"
	case rrActRecordOutOfOrder:
		return "record-out-of-order"
	case rrActRecordBackfill:
		return "record-backfill"
	case rrActRecordDuplicate:
		return "record-duplicate"
	case rrActRecordBatch:
		return "record-batch"
	case rrActRecordInvalid:
		return "record-invalid"
	case rrActDeleteValid:
		return "delete-valid"
	case rrActDeleteDuplicate:
		return "delete-duplicate"
	case rrActDeleteInvalid:
		return "delete-invalid"
	default:
		return "unknown"
	}
}

var rrActionDeck = []rrActionKind{
	rrActCreateDuplicate,
	rrActCreateInvalid,
	rrActUpdateValid,
	rrActUpdateInvalid,
	rrActRecordOutOfOrder,
	rrActRecordBackfill,
	rrActRecordDuplicate,
	rrActRecordBatch,
	rrActRecordInvalid,
	rrActDeleteValid,
	rrActDeleteDuplicate,
	rrActDeleteInvalid,
}

var rrRequiredActions = []rrActionKind{
	rrActCreateNew,
	rrActCreateBatch,
	rrActCreateDuplicate,
	rrActCreateInvalid,
	rrActUpdateValid,
	rrActUpdateInvalid,
	rrActRecordValid,
	rrActRecordOutOfOrder,
	rrActRecordBackfill,
	rrActRecordDuplicate,
	rrActRecordBatch,
	rrActRecordInvalid,
	rrActDeleteValid,
	rrActDeleteDuplicate,
	rrActDeleteInvalid,
}

func rrStepsPerSeed() int {
	return rrWarmupSteps + len(rrActionDeck)*rrDeckCycles
}

type rrProject struct {
	name string
	id   external.ProjectID
}

type rrSessionInfo struct {
	name    string
	id      session.SessionID
	project external.ProjectID
}

type rrEnv struct {
	t                *testing.T
	f                *fixture
	projects         []rrProject
	sessions         []rrSessionInfo
	projectNameByID  map[external.ProjectID]string
	sessionNameByID  map[session.SessionID]string
	sessionIDByName  map[string]session.SessionID
	calls            []string
	referencedBefore map[EventID]bool
	backfilledBefore map[EventID]EventID
	coverage         rrCoverage
}

type rrCoverage struct {
	recorded            map[Event]bool
	segments            int
	unknownResolve      int
	errorCodes          map[apperr.Code]bool
	depMet              int
	depUnmet            int
	deletesWithTwo      int
	deletesWithBackfill int
	restoreEnded        int
	noteOnlyDiffs       int
}

func newRRCoverage() rrCoverage {
	return rrCoverage{
		recorded:   make(map[Event]bool),
		errorCodes: make(map[apperr.Code]bool),
	}
}

func (c *rrCoverage) merge(other rrCoverage) {
	for event := range other.recorded {
		c.recorded[event] = true
	}
	for code := range other.errorCodes {
		c.errorCodes[code] = true
	}
	c.segments += other.segments
	c.unknownResolve += other.unknownResolve
	c.depMet += other.depMet
	c.depUnmet += other.depUnmet
	c.deletesWithTwo += other.deletesWithTwo
	c.deletesWithBackfill += other.deletesWithBackfill
	c.restoreEnded += other.restoreEnded
	c.noteOnlyDiffs += other.noteOnlyDiffs
}

func (c *rrCoverage) observeChanges(changes []Change) {
	for _, change := range changes {
		switch change.Kind {
		case ChangeDependencyMet:
			c.depMet++
		case ChangeDependencyUnmet:
			c.depUnmet++
		}
	}
}

func rrConfigureExternal(f *fixture) {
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
	f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		sha = strings.ToLower(sha)
		switch sha {
		case rrRejectCommit:
			return external.Commit{}, "", apperr.New(apperr.InvalidArgument, "cannot resolve commit %q", sha)
		case rrMissingCommit:
			return external.Commit{}, external.CommitMissing, nil
		case rrUnknownCommit:
			return external.Commit{SHA: sha}, external.CommitUnknown, nil
		}
		for _, full := range rrFullCommits {
			if full == sha || strings.HasPrefix(full, sha) {
				return external.Commit{SHA: full}, external.CommitExists, nil
			}
		}
		return external.Commit{}, external.CommitMissing, nil
	}
	f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		tip = strings.ToLower(tip)
		base = strings.ToLower(base)
		if rrCommitIndex(tip) < 0 || rrCommitIndex(base) < 0 {
			return nil, errors.New("fake external: repository unavailable")
		}
		if tip == base {
			return nil, apperr.New(apperr.InvalidArgument, "base cannot be commit itself")
		}
		var chain []string
		cur := tip
		for cur != "" && cur != base {
			chain = append(chain, cur)
			cur = rrCommitParent(cur)
		}
		if cur != base {
			return nil, apperr.New(apperr.InvalidArgument, "base is not an ancestor of commit")
		}
		return chain, nil
	}
}

func newRREnv(t *testing.T) *rrEnv {
	t.Helper()
	f := newFixture(t)
	rrConfigureExternal(f)
	env := &rrEnv{
		t:                t,
		f:                f,
		projectNameByID:  make(map[external.ProjectID]string),
		sessionNameByID:  make(map[session.SessionID]string),
		sessionIDByName:  make(map[string]session.SessionID),
		referencedBefore: make(map[EventID]bool),
		backfilledBefore: make(map[EventID]EventID),
		coverage:         newRRCoverage(),
	}
	for _, name := range []string{"example/app", "example/other"} {
		id := f.external.addProject(name)
		env.projects = append(env.projects, rrProject{name: name, id: id})
		env.projectNameByID[id] = name
	}
	defs := []struct {
		name    string
		project external.ProjectID
	}{
		{"architect-a", env.projects[0].id},
		{"engineer-1", env.projects[0].id},
		{"engineer-2", env.projects[1].id},
	}
	for _, def := range defs {
		id := f.sessions.add(def.name, def.project)
		env.sessions = append(env.sessions, rrSessionInfo{name: def.name, id: id, project: def.project})
		env.sessionNameByID[id] = def.name
		env.sessionIDByName[def.name] = id
	}
	return env
}

func newRRReplayFixture(t *testing.T, env *rrEnv) *fixture {
	t.Helper()
	rf := newFixture(t)
	for _, p := range env.projects {
		rf.external.addProject(p.name)
	}
	for _, s := range env.sessions {
		rf.sessions.add(s.name, s.project)
	}
	return rf
}

type rrDBState struct {
	book         book
	itemIDs      []ItemID
	items        map[ItemID]itemRow
	events       []eventRow
	eventsByItem map[ItemID][]eventRow
	eventByID    map[EventID]eventRow
	maxEventID   EventID
	maxSeq       int64
}

func rrAllItemIDs(t *testing.T, db *gorm.DB) []ItemID {
	t.Helper()
	var rows []itemRow
	if err := db.Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("ledger random: loading items: %v", err)
	}
	ids := make([]ItemID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

func rrLoadBook(t *testing.T, f *fixture) book {
	t.Helper()
	ids := rrAllItemIDs(t, f.db)
	var b book
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		b, err = f.svc.loadBook(tx, ids...)
		return err
	})
	if err != nil {
		t.Fatalf("ledger random: loading book: %v", err)
	}
	return b
}

func rrLoadState(t *testing.T, f *fixture) rrDBState {
	t.Helper()
	st := rrDBState{
		items:        make(map[ItemID]itemRow),
		eventsByItem: make(map[ItemID][]eventRow),
		eventByID:    make(map[EventID]eventRow),
	}
	var itemRows []itemRow
	var eventRows []eventRow
	var lastRows []changeRow
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := tx.Order("id ASC").Find(&itemRows).Error; err != nil {
			return err
		}
		ids := make([]ItemID, len(itemRows))
		for i, row := range itemRows {
			ids[i] = row.ID
		}
		var err error
		st.book, err = f.svc.loadBook(tx, ids...)
		if err != nil {
			return err
		}
		if err := tx.Order("id ASC").Find(&eventRows).Error; err != nil {
			return err
		}
		return tx.Select("seq").Order("seq DESC").Limit(1).Find(&lastRows).Error
	})
	if err != nil {
		t.Fatalf("ledger random: loading state: %v", err)
	}
	for _, row := range itemRows {
		st.items[row.ID] = row
		st.itemIDs = append(st.itemIDs, row.ID)
		st.eventsByItem[row.ID] = nil
	}
	for _, row := range eventRows {
		st.events = append(st.events, row)
		st.eventByID[row.ID] = row
		if row.ID > st.maxEventID {
			st.maxEventID = row.ID
		}
		st.eventsByItem[row.ItemID] = append(st.eventsByItem[row.ItemID], row)
	}
	if len(lastRows) > 0 {
		st.maxSeq = lastRows[0].Seq
	}
	for itemID := range st.eventsByItem {
		rows := st.eventsByItem[itemID]
		sort.SliceStable(rows, func(i, j int) bool {
			if rows[i].Position != rows[j].Position {
				return rows[i].Position < rows[j].Position
			}
			return rows[i].ID < rows[j].ID
		})
	}
	return st
}

type rrRowCounts struct {
	Events  int64
	Changes int64
	Metrics int64
}

func rrCurrentRowCounts(t *testing.T, db *gorm.DB) rrRowCounts {
	t.Helper()
	var counts rrRowCounts
	err := db.Raw(`SELECT
		(SELECT COUNT(*) FROM events) AS events,
		(SELECT COUNT(*) FROM ledger_changes) AS changes,
		(SELECT COUNT(*) FROM metrics) AS metrics`).Scan(&counts).Error
	if err != nil {
		t.Fatalf("ledger random: counting rows: %v", err)
	}
	return counts
}

func rrChangesAfter(t *testing.T, db *gorm.DB, seq int64) []changeRow {
	t.Helper()
	var rows []changeRow
	if err := db.Where("seq > ?", seq).Order("seq ASC").Find(&rows).Error; err != nil {
		t.Fatalf("ledger random: loading changes: %v", err)
	}
	return rows
}

func rrDerivedChanges(rows []changeRow) []Change {
	var out []Change
	for _, row := range rows {
		switch row.Kind {
		case ChangeDependencyMet, ChangeDependencyUnmet, ChangeChildrenEnded:
		default:
			continue
		}
		c := Change{Project: row.ProjectID, Kind: row.Kind}
		if row.ItemID != nil {
			c.Item = *row.ItemID
		}
		if row.Data != "" {
			c.Data = json.RawMessage(row.Data)
		}
		out = append(out, c)
	}
	return out
}

func rrJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(data)
}

func rrPlanSummary(p rrPlan, res toolResult) string {
	body := string(res.Body)
	if len(body) > 400 {
		body = body[:400] + "..."
	}
	return fmt.Sprintf("%s as=%q tool=ledger.%s args=%s -> status=%d code=%s body=%s",
		p.displayName(), p.as, p.tool, rrJSON(p.args), res.Status, res.Code, body)
}

type rrPlan struct {
	kind            rrActionKind
	as              string
	tool            string
	args            any
	expectSuccess   bool
	expectDuplicate bool
	replayDelete    bool
	restoreEnded    bool
	logLabel        string
}

func (p rrPlan) displayName() string {
	if p.logLabel != "" {
		return p.logLabel
	}
	return rrActionKindName(p.kind)
}

func (env *rrEnv) invoke(t *testing.T, plan rrPlan, label string) toolResult {
	t.Helper()
	res := env.f.call(t, plan.as, plan.tool, plan.args)
	copied := plan
	if label != "" {
		copied.logLabel = label
	}
	env.calls = append(env.calls, rrPlanSummary(copied, res))
	return res
}

func rrCallLog(env *rrEnv) string {
	return strings.Join(env.calls, "\n")
}

type rrExpect struct {
	derive func(book, ItemID) derived
	diff   func(before, after book, changed map[ItemID]cause) []Change
}

type rrModelEndedState struct {
	last map[ItemID]modelEndedResult
}

func newRRModelEndedState() *rrModelEndedState {
	return &rrModelEndedState{last: make(map[ItemID]modelEndedResult)}
}

func (s *rrModelEndedState) observe(b book) {
	for id := range b.Items {
		if modelDerive(b, id).Ended {
			continue
		}
		s.last[id] = modelEndedResult{
			StartMet:      modelStepMet(b, id, StepStart),
			BoardMet:      modelStepMet(b, id, StepBoard),
			ChildrenEnded: modelDerive(b, id).ChildrenEnded,
		}
	}
}

func (s *rrModelEndedState) diff(before, after book, changed map[ItemID]cause) []Change {
	s.observe(before)
	changes := modelDiffWithRecorded(before, after, changed, modelDefaultRules(), s.last)
	s.observe(after)
	return changes
}

func rrDefaultExpect() rrExpect {
	tracker := newRRModelEndedState()
	return rrExpect{derive: modelDerive, diff: tracker.diff}
}

func rrNormalizeDerived(d derived) derived {
	if d.Blocked != nil {
		b := *d.Blocked
		b.Since = time.Time{}
		d.Blocked = &b
	}
	return d
}

func rrCheckModel(after, before book, changed map[ItemID]cause, appended []Change, expect rrExpect) error {
	for _, id := range randomSortedItemIDs(after) {
		got := derive(after, id)
		want := expect.derive(after, id)
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("derive item %d: got %+v, want %+v", id, got, want)
		}
	}
	wantChanges := expect.diff(before, after, changed)
	if !reflect.DeepEqual(appended, wantChanges) {
		return fmt.Errorf("derived changes: got %s, want %s", formatRandomChanges(appended), formatRandomChanges(wantChanges))
	}
	return nil
}

func rrCheckFailedCall(before, after string) error {
	if before != after {
		return fmt.Errorf("failed call changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	return nil
}

func rrExecuteFailedCall(t *testing.T, env *rrEnv, plan rrPlan, execute func() toolResult) (toolResult, error) {
	t.Helper()
	before := dbtest.Dump(t, env.f.db)
	res := execute()
	after := dbtest.Dump(t, env.f.db)
	if res.Status < 400 {
		return res, fmt.Errorf("expected a failed call, got status=%d body=%s", res.Status, res.Body)
	}
	if err := rrCheckFailedCall(before, after); err != nil {
		return res, err
	}
	return res, nil
}

type rrOutput struct {
	create ledgerCreateOutput
	update ledgerListItem
	record ledgerRecordOutput
	del    ledgerDeleteOutput
}

func rrDecodeOutput(t *testing.T, plan rrPlan, res toolResult) (rrOutput, error) {
	t.Helper()
	var out rrOutput
	switch plan.tool {
	case "create":
		if err := json.Unmarshal(res.Body, &out.create); err != nil {
			return out, fmt.Errorf("decoding create response %s: %w", res.Body, err)
		}
	case "update":
		if err := json.Unmarshal(res.Body, &out.update); err != nil {
			return out, fmt.Errorf("decoding update response %s: %w", res.Body, err)
		}
	case "record":
		if err := json.Unmarshal(res.Body, &out.record); err != nil {
			return out, fmt.Errorf("decoding record response %s: %w", res.Body, err)
		}
	case "delete":
		if err := json.Unmarshal(res.Body, &out.del); err != nil {
			return out, fmt.Errorf("decoding delete response %s: %w", res.Body, err)
		}
	default:
		return out, fmt.Errorf("unknown tool %q", plan.tool)
	}
	return out, nil
}

func rrNormBlocked(b *ledgerBlocked) *ledgerBlocked {
	if b == nil {
		return nil
	}
	return &ledgerBlocked{Step: b.Step, Since: b.Since.UTC()}
}

func rrNormCreateItem(item ledgerCreateItem) ledgerCreateItem {
	item.Duplicate = false
	item.StatusAt = item.StatusAt.UTC()
	item.Blocked = rrNormBlocked(item.Blocked)
	return item
}

func rrNormListElement(item ledgerListItem) ledgerListItem {
	item.StatusAt = item.StatusAt.UTC()
	item.Blocked = rrNormBlocked(item.Blocked)
	return item
}

func rrNormRecordResult(rec ledgerRecordResult) ledgerRecordResult {
	rec.Duplicate = false
	rec.At = rec.At.UTC()
	return rec
}

func rrNormDeleteOutput(out ledgerDeleteOutput) ledgerDeleteOutput {
	out.Duplicate = false
	out.Item = rrNormListElement(out.Item)
	return out
}

func rrNormalizeOutput(out rrOutput) rrOutput {
	out.create.Items = append([]ledgerCreateItem(nil), out.create.Items...)
	for i := range out.create.Items {
		out.create.Items[i] = rrNormCreateItem(out.create.Items[i])
	}
	out.update = rrNormListElement(out.update)
	out.record.Records = append([]ledgerRecordResult(nil), out.record.Records...)
	for i := range out.record.Records {
		out.record.Records[i] = rrNormRecordResult(out.record.Records[i])
	}
	out.del = rrNormDeleteOutput(out.del)
	return out
}

func rrCheckDuplicateFlag(plan rrPlan, out rrOutput) error {
	switch plan.tool {
	case "create":
		for _, item := range out.create.Items {
			if !item.Duplicate {
				return fmt.Errorf("create item %d: duplicate = false, want true", item.ID)
			}
		}
	case "record":
		for _, rec := range out.record.Records {
			if !rec.Duplicate {
				return fmt.Errorf("record item %d event %d: duplicate = false, want true", rec.Item.ID, rec.EventID)
			}
		}
	case "delete":
		if !out.del.Duplicate {
			return fmt.Errorf("delete event: duplicate = false, want true")
		}
	case "update":
	}
	return nil
}

func rrOutputForTool(out rrOutput, tool string) any {
	switch tool {
	case "create":
		return out.create
	case "update":
		return out.update
	case "record":
		return out.record
	case "delete":
		return out.del
	default:
		return out
	}
}

func rrCompareRetry(plan rrPlan, first, retry rrOutput) error {
	firstNorm := rrNormalizeOutput(first)
	retryNorm := rrNormalizeOutput(retry)
	if err := rrCheckDuplicateFlag(plan, retry); err != nil {
		return fmt.Errorf("retry: %w\nfirst: %s\nretry: %s",
			err, rrJSON(rrOutputForTool(first, plan.tool)), rrJSON(rrOutputForTool(retry, plan.tool)))
	}
	if !reflect.DeepEqual(firstNorm, retryNorm) {
		return fmt.Errorf("retry returned different content:\nfirst: %s\nretry: %s",
			rrJSON(rrOutputForTool(first, plan.tool)), rrJSON(rrOutputForTool(retry, plan.tool)))
	}
	return nil
}

func rrRetryStability(t *testing.T, env *rrEnv, plan rrPlan, first rrOutput, execute func() toolResult) error {
	t.Helper()
	before := rrCurrentRowCounts(t, env.f.db)
	res := execute()
	if res.Status < 200 || res.Status >= 300 {
		return fmt.Errorf("retry failed: status=%d code=%s body=%s", res.Status, res.Code, res.Body)
	}
	retry, err := rrDecodeOutput(t, plan, res)
	if err != nil {
		return err
	}
	if err := rrCompareRetry(plan, first, retry); err != nil {
		return err
	}
	after := rrCurrentRowCounts(t, env.f.db)
	if after.Events != before.Events {
		return fmt.Errorf("retry appended events: before=%d after=%d", before.Events, after.Events)
	}
	if after.Changes != before.Changes {
		return fmt.Errorf("retry appended changes: before=%d after=%d", before.Changes, after.Changes)
	}
	if after.Metrics != before.Metrics {
		return fmt.Errorf("retry appended metrics: before=%d after=%d", before.Metrics, after.Metrics)
	}
	return nil
}

type rrGen struct {
	env            *rrEnv
	rng            *rand.Rand
	seed           int64
	seedIndex      int
	coverageEvents []Event
	titleSeq       int
	issueSeq       int
	noteSeq        int
	reasonSeq      int
	deck           []rrActionKind
	counts         map[rrActionKind]int
	warmupRecord   int
	warmupNoteOnly bool
	warmupInvalid  int
	warmupBackfill int
	warmupRestore  int
	restoreWaiter  ItemID
	restoreTarget  ItemID
	restoreMet     bool
}

func newRRGen(env *rrEnv, seed int64) *rrGen {
	g := &rrGen{
		env:           env,
		rng:           rand.New(rand.NewSource(seed)),
		seed:          seed,
		seedIndex:     -1,
		counts:        make(map[rrActionKind]int),
		warmupRecord:  -1,
		warmupInvalid: -1,
	}
	for i, value := range rrSeeds {
		if value == seed {
			g.seedIndex = i
			break
		}
	}
	if g.seedIndex >= 0 {
		start := g.seedIndex * len(rrCoverageEvents) / len(rrSeeds)
		end := (g.seedIndex + 1) * len(rrCoverageEvents) / len(rrSeeds)
		g.coverageEvents = append([]Event(nil), rrCoverageEvents[start:end]...)
	} else {
		g.coverageEvents = append([]Event(nil), rrCoverageEvents[:4]...)
	}
	return g
}

func (g *rrGen) nextTitle() int {
	g.titleSeq++
	return g.titleSeq
}

func (g *rrGen) nextIssue() int {
	g.issueSeq++
	return g.issueSeq
}

func (g *rrGen) nextNote() string {
	g.noteSeq++
	return fmt.Sprintf("note-%d", g.noteSeq)
}

func (g *rrGen) nextReason() int {
	g.reasonSeq++
	return g.reasonSeq
}

func (g *rrGen) refillDeck() {
	deck := append([]rrActionKind(nil), rrActionDeck...)
	g.rng.Shuffle(len(deck), func(i, j int) {
		deck[i], deck[j] = deck[j], deck[i]
	})
	// Duplicate deletion needs an already deleted event, which only this
	// cycle's valid deletion creates.
	validIdx, dupIdx := -1, -1
	for i, kind := range deck {
		switch kind {
		case rrActDeleteValid:
			validIdx = i
		case rrActDeleteDuplicate:
			dupIdx = i
		}
	}
	if validIdx > dupIdx && validIdx >= 0 && dupIdx >= 0 {
		deck[validIdx], deck[dupIdx] = deck[dupIdx], deck[validIdx]
	}
	g.deck = deck
}

func (g *rrGen) nextKind(step int) rrActionKind {
	switch {
	case step == 0:
		return rrActCreateNew
	case step == 1:
		return rrActCreateBatch
	case step >= 2 && step <= 6:
		if g.seedIndex == 0 {
			if step == 3 {
				g.warmupBackfill = 1
				return rrActRecordBackfill
			}
			index := step - 2
			if step > 3 {
				index = step - 3
			}
			g.warmupRecord = index
			return rrActRecordValid
		}
		if step <= 5 {
			g.warmupRecord = step - 2
			return rrActRecordValid
		}
		g.warmupBackfill = 2
		return rrActRecordBackfill
	case step == 7:
		g.warmupNoteOnly = true
		return rrActRecordValid
	case step >= 8 && step <= 10:
		g.warmupInvalid = step - 8
		return rrActRecordInvalid
	case step >= 11 && step <= 13:
		g.warmupRestore = step - 10
		if step == 13 {
			return rrActDeleteValid
		}
		return rrActRecordValid
	}
	if len(g.deck) == 0 {
		g.refillDeck()
	}
	kind := g.deck[0]
	g.deck = g.deck[1:]
	return kind
}

func (g *rrGen) advanceClock() {
	minutes := g.rng.Intn(6)
	g.env.f.clock.Advance(time.Duration(minutes) * time.Minute)
}

func (g *rrGen) randomSession() rrSessionInfo {
	return g.env.sessions[g.rng.Intn(len(g.env.sessions))]
}

func (g *rrGen) caller() string {
	return g.randomSession().name
}

func (g *rrGen) randomProject() rrProject {
	return g.env.projects[g.rng.Intn(len(g.env.projects))]
}

func (g *rrGen) randomItemsOfKind(st rrDBState, kind Kind, project external.ProjectID, anyProject bool) []ItemID {
	var ids []ItemID
	for _, id := range st.itemIDs {
		row := st.items[id]
		if row.Kind != kind {
			continue
		}
		if !anyProject && row.ProjectID != project {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

func (g *rrGen) randomUntil(kind Kind) Event {
	switch kind {
	case KindTask:
		return EventCompleted
	case KindUnit:
		choices := []Event{EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded, EventCompleted}
		return choices[g.rng.Intn(len(choices))]
	case KindWorkItem:
		choices := []Event{EventStarted, EventCompleted}
		return choices[g.rng.Intn(len(choices))]
	default:
		return EventCompleted
	}
}

func rrStrPtr(s string) *string { return &s }

func rrIntPtr(n int) *int { return &n }

func rrSprintID(id ItemID) string { return strconv.FormatInt(int64(id), 10) }

func (g *rrGen) randomCommitField() string {
	full := rrFullCommits[g.rng.Intn(len(rrFullCommits))]
	if g.rng.Intn(2) == 0 {
		return full[:7]
	}
	return full
}

func (g *rrGen) randomAncestorPair() (commit, base string) {
	ci := 1 + g.rng.Intn(len(rrFullCommits)-1)
	bi := g.rng.Intn(ci)
	commit, base = rrFullCommits[ci], rrFullCommits[bi]
	if g.rng.Intn(2) == 0 {
		commit = commit[:7]
	}
	if g.rng.Intn(2) == 0 {
		base = base[:7]
	}
	return commit, base
}

func (g *rrGen) contentFor(ev Event) (assignee, commit, base, branch, note string) {
	note = g.nextNote()
	switch ev {
	case EventDispatched:
		assignee = g.randomSession().name
	case EventReplanned:
	case EventStarted:
		if g.rng.Intn(2) == 0 {
			branch = fmt.Sprintf("branch-%d", g.nextTitle())
		}
	case EventSubmitted:
		if g.rng.Intn(2) == 0 {
			commit = g.randomCommitField()
		}
	case EventReturned:
		if g.rng.Intn(2) == 0 {
			commit = g.randomCommitField()
		}
	case EventApproved:
		if g.rng.Intn(2) == 0 {
			commit = g.randomCommitField()
		}
	case EventBoarded:
		commit, base = g.randomAncestorPair()
		branch = fmt.Sprintf("segment-%d", g.nextTitle())
	case EventUnboarded:
	case EventLanded:
		commit = g.randomCommitField()
		if g.rng.Intn(2) == 0 {
			if ci := rrCommitIndex(g.resolveCommitForContent(commit)); ci > 0 {
				base = rrFullCommits[g.rng.Intn(ci)]
				if g.rng.Intn(2) == 0 {
					base = base[:7]
				}
			}
		}
	case EventCompleted:
	case EventWithdrawn:
	case EventReopened:
	case EventCreated:
	}
	return assignee, commit, base, branch, note
}

func (g *rrGen) resolveCommitForContent(ref string) string {
	for _, full := range rrFullCommits {
		if full == ref || strings.HasPrefix(full, ref) {
			return full
		}
	}
	return ""
}

func (g *rrGen) randomMetricsNonEmpty() []ledgerRecordMetric {
	names := []string{"tokens", "lines", "cost", "turns"}
	g.rng.Shuffle(len(names), func(i, j int) {
		names[i], names[j] = names[j], names[i]
	})
	n := 1 + g.rng.Intn(3)
	if n > len(names) {
		n = len(names)
	}
	out := make([]ledgerRecordMetric, 0, n)
	for i := 0; i < n; i++ {
		value := float64(g.rng.Intn(1000))
		out = append(out, ledgerRecordMetric{Name: names[i], Value: &value})
	}
	return out
}

func (g *rrGen) prepare(st rrDBState, kind rrActionKind) (rrPlan, bool) {
	switch kind {
	case rrActCreateNew:
		return g.prepareCreateNew(st)
	case rrActCreateBatch:
		return g.prepareCreateBatch(st)
	case rrActCreateDuplicate:
		return g.prepareCreateDuplicate(st)
	case rrActCreateInvalid:
		return g.prepareCreateInvalid(st)
	case rrActUpdateValid:
		return g.prepareUpdateValid(st)
	case rrActUpdateInvalid:
		return g.prepareUpdateInvalid(st)
	case rrActRecordValid:
		return g.prepareRecordValid(st)
	case rrActRecordOutOfOrder:
		return g.prepareRecordOutOfOrder(st)
	case rrActRecordBackfill:
		return g.prepareRecordBackfill(st)
	case rrActRecordDuplicate:
		return g.prepareRecordDuplicate(st)
	case rrActRecordBatch:
		return g.prepareRecordBatch(st)
	case rrActRecordInvalid:
		return g.prepareRecordInvalid(st)
	case rrActDeleteValid:
		return g.prepareDeleteValid(st)
	case rrActDeleteDuplicate:
		return g.prepareDeleteDuplicate(st)
	case rrActDeleteInvalid:
		return g.prepareDeleteInvalid(st)
	default:
		return rrPlan{}, false
	}
}

func (g *rrGen) fallback(st rrDBState) (rrPlan, bool) {
	for _, kind := range []rrActionKind{
		rrActCreateNew,
		rrActRecordValid,
		rrActUpdateValid,
		rrActDeleteInvalid,
		rrActCreateInvalid,
	} {
		if plan, ok := g.prepare(st, kind); ok {
			return plan, true
		}
	}
	return rrPlan{}, false
}

func (g *rrGen) prepareCreateNew(st rrDBState) (rrPlan, bool) {
	project := g.randomProject()
	as := g.caller()
	kind := KindUnit
	parent := ""
	hasParent := false
	var unitIDs []ItemID
	for _, id := range st.itemIDs {
		if st.items[id].Kind == KindUnit && st.items[id].ProjectID == project.id {
			unitIDs = append(unitIDs, id)
		}
	}
	var taskIDs []ItemID
	for _, id := range st.itemIDs {
		if st.items[id].Kind == KindTask && st.items[id].ProjectID == project.id {
			taskIDs = append(taskIDs, id)
		}
	}
	if len(st.itemIDs) == 0 {
		if g.rng.Intn(2) == 0 {
			kind = KindTask
		}
	} else {
		switch roll := g.rng.Intn(10); {
		case roll < 2:
			kind = KindTask
		case roll < 7:
			kind = KindUnit
		default:
			if len(unitIDs) > 0 {
				kind = KindWorkItem
			} else {
				kind = KindUnit
			}
		}
	}
	var parentID ItemID
	switch kind {
	case KindUnit:
		if len(taskIDs) > 0 && g.rng.Intn(4) != 0 {
			parentID = taskIDs[g.rng.Intn(len(taskIDs))]
			parent = rrSprintID(parentID)
			hasParent = true
		}
	case KindWorkItem:
		parentID = unitIDs[g.rng.Intn(len(unitIDs))]
		parent = rrSprintID(parentID)
		hasParent = true
	}
	item := ledgerCreateItemInput{
		Kind:  string(kind),
		Title: fmt.Sprintf("%s-%d", kind, g.nextTitle()),
	}
	if hasParent {
		item.Parent = rrStrPtr(parent)
	}
	if kind != KindWorkItem && g.rng.Intn(2) == 0 {
		issue := g.nextIssue()
		item.Issue = &issue
	}
	if kind != KindTask && len(st.itemIDs) > 0 && g.rng.Intn(2) == 0 {
		var deps []ledgerDependencyInput
		count := 1
		if g.rng.Intn(2) == 0 {
			count = 2
		}
		seen := make(map[string]bool)
		for tries := 0; len(deps) < count && tries < 12; tries++ {
			target := st.itemIDs[g.rng.Intn(len(st.itemIDs))]
			targetKind := st.items[target].Kind
			until := g.randomUntil(targetKind)
			blocks := StepStart
			if kind == KindUnit && g.rng.Intn(2) == 0 {
				blocks = StepBoard
			}
			key := fmt.Sprintf("%d|%s|%s", target, until, blocks)
			if seen[key] {
				continue
			}
			candidate := ledgerDependencyInput{
				On:     rrSprintID(target),
				Until:  string(until),
				Blocks: string(blocks),
				Reason: fmt.Sprintf("dep-%d", g.nextReason()),
			}
			if rrCreateDepsWouldCycle(st, kind, parentID, append(append([]ledgerDependencyInput(nil), deps...), candidate)) {
				continue
			}
			seen[key] = true
			deps = append(deps, candidate)
		}
		if len(deps) > 0 {
			item.DependsOn = &deps
		}
	}
	projectName := project.name
	return rrPlan{
		kind:          rrActCreateNew,
		as:            as,
		tool:          "create",
		args:          ledgerCreateInput{Project: &projectName, Items: []ledgerCreateItemInput{item}},
		expectSuccess: true,
	}, true
}

func rrCreateDepsWouldCycle(st rrDBState, kind Kind, parent ItemID, deps []ledgerDependencyInput) bool {
	tempID := ItemID(1)
	for _, id := range st.itemIDs {
		if id >= tempID {
			tempID = id + 1
		}
	}
	sim := randomCloneBook(st.book)
	sim.Items[tempID] = bookItem{ID: tempID, Parent: parent, Kind: kind}
	for _, dep := range deps {
		target, err := strconv.ParseInt(dep.On, 10, 64)
		if err != nil {
			return true
		}
		sim.Deps = append(sim.Deps, bookDep{
			Waiter: tempID,
			On:     ItemID(target),
			Until:  Event(dep.Until),
			Blocks: Step(dep.Blocks),
			Reason: dep.Reason,
		})
	}
	_, hasCycle := cycle(sim, nil)
	return hasCycle
}

func (g *rrGen) prepareCreateBatch(st rrDBState) (rrPlan, bool) {
	project := g.randomProject()
	as := g.caller()
	taskIssue := g.nextIssue()
	unitIssue := g.nextIssue()
	taskTitle := fmt.Sprintf("task-%d", g.nextTitle())
	unitTitle := fmt.Sprintf("unit-%d", g.nextTitle())
	workTitle := fmt.Sprintf("work-item-%d", g.nextTitle())
	unitParent := "#" + strconv.Itoa(taskIssue)
	workParent := "#" + strconv.Itoa(unitIssue)
	deps := []ledgerDependencyInput{{
		On:     workParent,
		Until:  string(EventStarted),
		Blocks: string(StepStart),
		Reason: fmt.Sprintf("dep-%d", g.nextReason()),
	}}
	items := []ledgerCreateItemInput{
		{
			Kind:  string(KindTask),
			Title: taskTitle,
			Issue: &taskIssue,
		},
		{
			Kind:   string(KindUnit),
			Title:  unitTitle,
			Parent: &unitParent,
			Issue:  &unitIssue,
		},
		{
			Kind:      string(KindWorkItem),
			Title:     workTitle,
			Parent:    &workParent,
			DependsOn: &deps,
		},
	}
	projectName := project.name
	return rrPlan{
		kind:          rrActCreateBatch,
		as:            as,
		tool:          "create",
		args:          ledgerCreateInput{Project: &projectName, Items: items},
		expectSuccess: true,
	}, true
}

func (g *rrGen) prepareCreateDuplicate(st rrDBState) (rrPlan, bool) {
	var candidates []ItemID
	for _, id := range st.itemIDs {
		if !modelDerive(st.book, id).Ended {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return rrPlan{}, false
	}
	id := candidates[g.rng.Intn(len(candidates))]
	row := st.items[id]
	projectName := g.env.projectNameByID[row.ProjectID]
	item := ledgerCreateItemInput{
		Kind:  string(row.Kind),
		Title: row.Title,
	}
	if row.Parent != nil {
		item.Parent = rrStrPtr(rrSprintID(*row.Parent))
	}
	if row.Issue != nil {
		issue := *row.Issue
		item.Issue = &issue
	}
	return rrPlan{
		kind:            rrActCreateDuplicate,
		as:              g.caller(),
		tool:            "create",
		args:            ledgerCreateInput{Project: &projectName, Items: []ledgerCreateItemInput{item}},
		expectSuccess:   true,
		expectDuplicate: true,
	}, true
}

func (g *rrGen) invalidPlan(kind rrActionKind, as, tool string, args any) rrPlan {
	return rrPlan{kind: kind, as: as, tool: tool, args: args, expectSuccess: false}
}

func (g *rrGen) prepareCreateInvalid(st rrDBState) (rrPlan, bool) {
	as := g.caller()
	var builds []func() rrPlan
	add := func(build func() rrPlan) { builds = append(builds, build) }

	add(func() rrPlan {
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{{Kind: "bogus", Title: "x"}},
		})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{{Kind: string(KindUnit), Title: "  "}},
		})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{{Kind: string(KindUnit), Title: "x", Parent: rrStrPtr("999999")}},
		})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{{Kind: string(KindWorkItem), Title: "work"}},
		})
	})
	add(func() rrPlan {
		title := fmt.Sprintf("dup-%d", g.nextTitle())
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{
				{Kind: string(KindTask), Title: title},
				{Kind: string(KindTask), Title: title},
			},
		})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Project: rrStrPtr("no/such/project"),
			Items:   []ledgerCreateItemInput{{Kind: string(KindTask), Title: "x"}},
		})
	})
	add(func() rrPlan {
		issue := 5
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{{Kind: string(KindWorkItem), Title: "work", Issue: &issue}},
		})
	})
	add(func() rrPlan {
		issue := -1
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{{Kind: string(KindTask), Title: "x", Issue: &issue}},
		})
	})
	add(func() rrPlan {
		issue := g.nextIssue()
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{
				{Kind: string(KindTask), Title: "a", Issue: &issue},
				{Kind: string(KindTask), Title: "b", Issue: &issue},
			},
		})
	})
	add(func() rrPlan {
		deps := []ledgerDependencyInput{{On: "1", Until: string(EventCompleted), Blocks: string(StepStart), Reason: "dep"}}
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{{Kind: string(KindTask), Title: "x", DependsOn: &deps}},
		})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
			Items: []ledgerCreateItemInput{{Kind: string(KindTask), Title: "x", Parent: rrStrPtr("1")}},
		})
	})
	for _, id := range st.itemIDs {
		row := st.items[id]
		if row.Issue == nil {
			continue
		}
		issue := *row.Issue
		projectName := g.env.projectNameByID[row.ProjectID]
		add(func() rrPlan {
			return g.invalidPlan(rrActCreateInvalid, as, "create", ledgerCreateInput{
				Project: &projectName,
				Items:   []ledgerCreateItemInput{{Kind: string(KindTask), Title: "taken", Issue: &issue}},
			})
		})
		break
	}
	if len(builds) == 0 {
		return rrPlan{}, false
	}
	return builds[g.rng.Intn(len(builds))](), true
}

type rrDepKey struct {
	on     ItemID
	until  Event
	blocks Step
}

type rrDepAdd struct {
	on     ItemID
	until  Event
	blocks Step
	reason string
}

type rrDepRem struct {
	on     ItemID
	until  *Event
	blocks *Step
}

func rrDepsOf(b book, id ItemID) []bookDep {
	var out []bookDep
	for _, dep := range b.Deps {
		if dep.Waiter == id {
			out = append(out, dep)
		}
	}
	return out
}

func rrSimulateUpdateCycle(st rrDBState, id ItemID, newParent *ItemID, parentSet bool, rems []rrDepRem, adds []rrDepAdd) bool {
	sim := randomCloneBook(st.book)
	if parentSet {
		item, ok := sim.Items[id]
		if !ok {
			return true
		}
		if newParent != nil {
			item.Parent = *newParent
		} else {
			item.Parent = 0
		}
		sim.Items[id] = item
	}
	final := make(map[rrDepKey]string)
	for _, dep := range st.book.Deps {
		if dep.Waiter == id {
			final[rrDepKey{on: dep.On, until: dep.Until, blocks: dep.Blocks}] = dep.Reason
		}
	}
	for _, rem := range rems {
		for key := range final {
			if key.on != rem.on {
				continue
			}
			if rem.until != nil && key.until != *rem.until {
				continue
			}
			if rem.blocks != nil && key.blocks != *rem.blocks {
				continue
			}
			delete(final, key)
		}
	}
	for _, add := range adds {
		final[rrDepKey{on: add.on, until: add.until, blocks: add.blocks}] = add.reason
	}
	deps := make([]bookDep, 0, len(st.book.Deps)+len(final))
	for _, dep := range st.book.Deps {
		if dep.Waiter == id {
			continue
		}
		deps = append(deps, dep)
	}
	for key, reason := range final {
		deps = append(deps, bookDep{Waiter: id, On: key.on, Until: key.until, Blocks: key.blocks, Reason: reason})
	}
	sim.Deps = deps
	_, hasCycle := cycle(sim, nil)
	return hasCycle
}

func (g *rrGen) prepareUpdateValid(st rrDBState) (rrPlan, bool) {
	if len(st.itemIDs) == 0 {
		return rrPlan{}, false
	}
	id := st.itemIDs[g.rng.Intn(len(st.itemIDs))]
	row := st.items[id]
	as := g.caller()
	in := ledgerUpdateInput{Item: rrSprintID(id)}
	fieldsSet := false
	if g.rng.Intn(12) != 0 {
		if g.rng.Intn(3) != 0 {
			title := fmt.Sprintf("title-%d", g.nextTitle())
			in.Title = &title
			fieldsSet = true
		}
		if row.Kind != KindWorkItem && g.rng.Intn(3) == 0 {
			if g.rng.Intn(3) == 0 {
				in.Issue = rrIntPtr(0)
			} else {
				in.Issue = rrIntPtr(g.nextIssue())
			}
			fieldsSet = true
		}
		if row.Kind != KindWorkItem && g.rng.Intn(4) == 0 {
			owner := g.randomSession().name
			in.Owner = &owner
			fieldsSet = true
		}
		var newParent *ItemID
		parentSet := false
		if g.rng.Intn(4) == 0 {
			switch row.Kind {
			case KindUnit:
				tasks := g.randomItemsOfKind(st, KindTask, row.ProjectID, false)
				if len(tasks) > 0 && g.rng.Intn(4) != 0 {
					p := tasks[g.rng.Intn(len(tasks))]
					newParent = &p
					parentSet = true
				} else if row.Parent != nil {
					zero := ItemID(0)
					newParent = &zero
					parentSet = true
				}
			case KindWorkItem:
				units := g.randomItemsOfKind(st, KindUnit, row.ProjectID, false)
				if len(units) > 0 {
					p := units[g.rng.Intn(len(units))]
					newParent = &p
					parentSet = true
				}
			}
		}
		var adds []rrDepAdd
		var rems []rrDepRem
		if row.Kind != KindTask && g.rng.Intn(3) == 0 {
			for tries := 0; tries < 6; tries++ {
				target := st.itemIDs[g.rng.Intn(len(st.itemIDs))]
				if target == id {
					continue
				}
				trow := st.items[target]
				until := g.randomUntil(trow.Kind)
				blocks := StepStart
				if row.Kind == KindUnit && g.rng.Intn(2) == 0 {
					blocks = StepBoard
				}
				add := rrDepAdd{on: target, until: until, blocks: blocks, reason: fmt.Sprintf("dep-%d", g.nextReason())}
				if rrSimulateUpdateCycle(st, id, newParent, parentSet, nil, []rrDepAdd{add}) {
					continue
				}
				adds = append(adds, add)
				break
			}
		}
		if g.rng.Intn(3) == 0 {
			itemDeps := rrDepsOf(st.book, id)
			if len(itemDeps) > 0 && g.rng.Intn(2) == 0 {
				dep := itemDeps[g.rng.Intn(len(itemDeps))]
				rem := rrDepRem{on: dep.On}
				if g.rng.Intn(2) == 0 {
					u := dep.Until
					rem.until = &u
				}
				if g.rng.Intn(2) == 0 {
					b := dep.Blocks
					rem.blocks = &b
				}
				candidate := append([]rrDepRem(nil), rems...)
				candidate = append(candidate, rem)
				if !rrSimulateUpdateCycle(st, id, newParent, parentSet, candidate, adds) {
					rems = candidate
				}
			}
		}
		for rrSimulateUpdateCycle(st, id, newParent, parentSet, rems, adds) {
			switch {
			case len(adds) > 0:
				adds = nil
			case len(rems) > 0:
				rems = nil
			case parentSet:
				parentSet = false
				newParent = nil
			default:
				goto depsDone
			}
		}
	depsDone:
		if parentSet {
			if newParent == nil || *newParent == 0 {
				in.Parent = rrStrPtr("")
			} else {
				in.Parent = rrStrPtr(rrSprintID(*newParent))
			}
			fieldsSet = true
		}
		for _, add := range adds {
			in.AddDependencies = append(in.AddDependencies, ledgerDependencyInput{
				On:     rrSprintID(add.on),
				Until:  string(add.until),
				Blocks: string(add.blocks),
				Reason: add.reason,
			})
			fieldsSet = true
		}
		for _, rem := range rems {
			in.RemoveDependencies = append(in.RemoveDependencies, ledgerUpdateRemoveDependency{
				On:     rrSprintID(rem.on),
				Until:  rem.until,
				Blocks: rem.blocks,
			})
			fieldsSet = true
		}
	}
	if !fieldsSet && g.rng.Intn(2) == 0 {
		title := fmt.Sprintf("title-%d", g.nextTitle())
		in.Title = &title
	}
	return rrPlan{
		kind:          rrActUpdateValid,
		as:            as,
		tool:          "update",
		args:          in,
		expectSuccess: true,
	}, true
}

func (g *rrGen) prepareUpdateInvalid(st rrDBState) (rrPlan, bool) {
	as := g.caller()
	var builds []func() rrPlan
	add := func(build func() rrPlan) { builds = append(builds, build) }
	add(func() rrPlan {
		return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: "999999"})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: ""})
	})
	if len(st.itemIDs) > 0 {
		id := st.itemIDs[g.rng.Intn(len(st.itemIDs))]
		ref := rrSprintID(id)
		row := st.items[id]
		add(func() rrPlan {
			return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: ref, Title: rrStrPtr("  ")})
		})
		if row.Kind != KindWorkItem {
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: ref, Issue: rrIntPtr(-1)})
			})
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: ref, Owner: rrStrPtr("ghost")})
			})
		}
	}
	for _, id := range st.itemIDs {
		row := st.items[id]
		ref := rrSprintID(id)
		switch row.Kind {
		case KindTask:
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: ref, Parent: rrStrPtr("1")})
			})
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{
					Item:            ref,
					AddDependencies: []ledgerDependencyInput{{On: "1", Until: string(EventCompleted), Blocks: string(StepStart), Reason: "dep"}},
				})
			})
		case KindWorkItem:
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: ref, Issue: rrIntPtr(1)})
			})
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: ref, Owner: rrStrPtr("engineer-1")})
			})
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: ref, Parent: rrStrPtr("")})
			})
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{
					Item:            ref,
					AddDependencies: []ledgerDependencyInput{{On: "1", Until: string(EventStarted), Blocks: string(StepBoard), Reason: "dep"}},
				})
			})
			if !modelDerive(st.book, id).Ended {
				add(func() rrPlan {
					return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{
						Item:            ref,
						AddDependencies: []ledgerDependencyInput{{On: ref, Until: string(EventStarted), Blocks: string(StepStart), Reason: "dep"}},
					})
				})
			}
		case KindUnit:
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{
					Item:            ref,
					AddDependencies: []ledgerDependencyInput{{On: "1", Until: string(Event("bogus")), Blocks: string(StepStart), Reason: "dep"}},
				})
			})
			if !modelDerive(st.book, id).Ended {
				add(func() rrPlan {
					return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{
						Item:            ref,
						AddDependencies: []ledgerDependencyInput{{On: ref, Until: string(EventStarted), Blocks: string(StepStart), Reason: "dep"}},
					})
				})
			}
		}
	}
	var nonWorkWithIssue []ItemID
	for _, id := range st.itemIDs {
		row := st.items[id]
		if row.Kind != KindWorkItem && row.Issue != nil {
			nonWorkWithIssue = append(nonWorkWithIssue, id)
		}
	}
	for _, target := range nonWorkWithIssue {
		targetRow := st.items[target]
		issue := *targetRow.Issue
		for _, id := range st.itemIDs {
			row := st.items[id]
			if id == target || row.Kind == KindWorkItem || row.ProjectID != targetRow.ProjectID {
				continue
			}
			ref := rrSprintID(id)
			add(func() rrPlan {
				return g.invalidPlan(rrActUpdateInvalid, as, "update", ledgerUpdateInput{Item: ref, Issue: &issue})
			})
			break
		}
		break
	}
	if len(builds) == 0 {
		return rrPlan{}, false
	}
	return builds[g.rng.Intn(len(builds))](), true
}

func (g *rrGen) recordPlan(kind rrActionKind, as string, in ledgerRecordInput) rrPlan {
	return rrPlan{
		kind:          kind,
		as:            as,
		tool:          "record",
		args:          in,
		expectSuccess: true,
	}
}

func (g *rrGen) coverageUnitID(st rrDBState) (ItemID, bool) {
	for _, dep := range st.book.Deps {
		item, ok := st.items[dep.On]
		if !ok || item.Kind != KindUnit {
			continue
		}
		if waiter, ok := st.items[dep.Waiter]; ok && waiter.Kind == KindWorkItem {
			return item.ID, true
		}
	}
	for _, id := range st.itemIDs {
		if st.items[id].Kind == KindUnit {
			return id, true
		}
	}
	return 0, false
}

func (g *rrGen) prepareCoverageRecord(st rrDBState, index int) (rrPlan, bool) {
	if index < 0 || index >= len(g.coverageEvents) {
		return rrPlan{}, false
	}
	unit, ok := g.coverageUnitID(st)
	if !ok {
		return rrPlan{}, false
	}
	ev := g.coverageEvents[index]
	assignee, commit, base, branch, note := g.contentFor(ev)
	if ev == EventSubmitted {
		commit = rrUnknownCommit
	}
	return g.recordPlan(rrActRecordValid, g.caller(), ledgerRecordInput{
		Items:    []string{rrSprintID(unit)},
		Event:    ev,
		Assignee: assignee,
		Commit:   commit,
		Base:     base,
		Branch:   branch,
		Note:     note,
	}), true
}

func (g *rrGen) prepareNoteOnlyRecord(st rrDBState) (rrPlan, bool) {
	unit, ok := g.coverageUnitID(st)
	if !ok {
		return rrPlan{}, false
	}
	rows := st.eventsByItem[unit]
	var target eventRow
	found := false
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].DeletedAt == nil && rows[i].Event != EventCreated {
			target = rows[i]
			found = true
			break
		}
	}
	if !found {
		return rrPlan{}, false
	}
	assignee := ""
	if target.Assignee != nil {
		assignee = g.env.sessionNameByID[*target.Assignee]
	}
	return g.recordPlan(rrActRecordValid, g.caller(), ledgerRecordInput{
		Items:    []string{rrSprintID(unit)},
		Event:    target.Event,
		Assignee: assignee,
		Commit:   target.Commit,
		Base:     target.Base,
		Branch:   target.Branch,
		Note:     g.nextNote(),
	}), true
}

func (g *rrGen) prepareTargetedBackfill(st rrDBState, mode int) (rrPlan, bool) {
	unit, ok := g.coverageUnitID(st)
	if !ok {
		return rrPlan{}, false
	}
	rows := st.eventsByItem[unit]
	var before eventRow
	found := false
	if mode == 1 {
		for _, row := range rows {
			if row.DeletedAt == nil && row.Event != EventCreated {
				before = row
				found = true
				break
			}
		}
	} else {
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].DeletedAt == nil && rows[i].Event != EventCreated {
				before = rows[i]
				found = true
				break
			}
		}
	}
	if !found {
		return rrPlan{}, false
	}
	ev := EventReopened
	if mode == 1 {
		ev = EventDispatched
	}
	assignee, commit, base, branch, note := g.contentFor(ev)
	return g.recordPlan(rrActRecordBackfill, g.caller(), ledgerRecordInput{
		Items:    []string{rrSprintID(unit)},
		Event:    ev,
		Assignee: assignee,
		Commit:   commit,
		Base:     base,
		Branch:   branch,
		Note:     note,
		Before:   recBefore(before.ID),
	}), true
}

func (g *rrGen) prepareTargetedInvalid(st rrDBState, index int) (rrPlan, bool) {
	as := g.caller()
	switch index {
	case 0:
		for _, id := range st.itemIDs {
			if st.items[id].Kind == KindTask {
				return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
					Items: []string{rrSprintID(id)}, Event: EventSubmitted, Note: "x",
				}), true
			}
		}
	case 1:
		unit, ok := g.coverageUnitID(st)
		if ok {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items: []string{rrSprintID(unit)}, Event: EventDispatched, Assignee: "ghost",
			}), true
		}
	case 2:
		unit, ok := g.coverageUnitID(st)
		if ok {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items: []string{rrSprintID(unit)}, Event: EventSubmitted, Commit: rrMissingCommit,
			}), true
		}
	}
	return rrPlan{}, false
}

func (g *rrGen) restoreDepPair(st rrDBState) (bookDep, bool) {
	for _, dep := range st.book.Deps {
		waiter, ok := st.items[dep.Waiter]
		if !ok || (waiter.Kind != KindUnit && waiter.Kind != KindWorkItem) {
			continue
		}
		if modelDerive(st.book, dep.Waiter).Ended {
			continue
		}
		target, ok := st.items[dep.On]
		if !ok || target.Kind != KindUnit || dep.Until != EventStarted {
			continue
		}
		return dep, true
	}
	return bookDep{}, false
}

func (g *rrGen) prepareRestoreEndRecord(st rrDBState) (rrPlan, bool) {
	dep, ok := g.restoreDepPair(st)
	if !ok {
		return rrPlan{}, false
	}
	g.restoreWaiter = dep.Waiter
	g.restoreTarget = dep.On
	g.restoreMet = modelDepMet(st.book, dep, modelDefaultRules())
	return g.recordPlan(rrActRecordValid, g.caller(), ledgerRecordInput{
		Items: []string{rrSprintID(dep.Waiter)},
		Event: EventCompleted,
		Note:  g.nextNote(),
	}), true
}

func (g *rrGen) prepareRestoreToggleRecord(st rrDBState) (rrPlan, bool) {
	if g.restoreWaiter == 0 || g.restoreTarget == 0 {
		return rrPlan{}, false
	}
	if _, ok := st.items[g.restoreWaiter]; !ok {
		return rrPlan{}, false
	}
	if _, ok := st.items[g.restoreTarget]; !ok {
		return rrPlan{}, false
	}
	ev := EventStarted
	if g.restoreMet {
		ev = EventReturned
	}
	assignee, commit, base, branch, note := g.contentFor(ev)
	return g.recordPlan(rrActRecordValid, g.caller(), ledgerRecordInput{
		Items:    []string{rrSprintID(g.restoreTarget)},
		Event:    ev,
		Assignee: assignee,
		Commit:   commit,
		Base:     base,
		Branch:   branch,
		Note:     note,
	}), true
}

func (g *rrGen) prepareRestoreDelete(st rrDBState) (rrPlan, bool) {
	if g.restoreWaiter == 0 {
		return rrPlan{}, false
	}
	var target eventRow
	found := false
	for _, ev := range st.eventsByItem[g.restoreWaiter] {
		if ev.DeletedAt != nil || ev.Event != EventCompleted {
			continue
		}
		if !found || ev.ID > target.ID {
			target = ev
			found = true
		}
	}
	if !found {
		return rrPlan{}, false
	}
	return rrPlan{
		kind:          rrActDeleteValid,
		as:            g.caller(),
		tool:          "delete",
		args:          ledgerDeleteInput{Event: int64(target.ID), Reason: fmt.Sprintf("delete-%d", g.nextReason())},
		expectSuccess: true,
		replayDelete:  true,
		restoreEnded:  true,
	}, true
}

func (g *rrGen) prepareRecordValid(st rrDBState) (rrPlan, bool) {
	if g.warmupRestore == 1 || g.warmupRestore == 2 {
		mode := g.warmupRestore
		g.warmupRestore = 0
		var plan rrPlan
		var ok bool
		if mode == 1 {
			plan, ok = g.prepareRestoreEndRecord(st)
		} else {
			plan, ok = g.prepareRestoreToggleRecord(st)
		}
		if ok {
			return plan, true
		}
	}
	if g.warmupNoteOnly {
		g.warmupNoteOnly = false
		if plan, ok := g.prepareNoteOnlyRecord(st); ok {
			return plan, true
		}
	}
	if g.warmupRecord >= 0 {
		index := g.warmupRecord
		g.warmupRecord = -1
		if plan, ok := g.prepareCoverageRecord(st, index); ok {
			return plan, true
		}
	}
	if len(st.itemIDs) == 0 {
		return rrPlan{}, false
	}
	id := st.itemIDs[g.rng.Intn(len(st.itemIDs))]
	row := st.items[id]
	choices := randomApplicableEvents(row.Kind)
	if len(choices) == 0 {
		return rrPlan{}, false
	}
	ev := choices[g.rng.Intn(len(choices))]
	assignee, commit, base, branch, note := g.contentFor(ev)
	in := ledgerRecordInput{
		Items:    []string{rrSprintID(id)},
		Event:    ev,
		Assignee: assignee,
		Commit:   commit,
		Base:     base,
		Branch:   branch,
		Note:     note,
	}
	if g.counts[rrActRecordValid] == 0 || g.rng.Intn(2) == 0 {
		in.Metrics = g.randomMetricsNonEmpty()
	}
	return g.recordPlan(rrActRecordValid, g.caller(), in), true
}

func (g *rrGen) prepareRecordOutOfOrder(st rrDBState) (rrPlan, bool) {
	if len(st.itemIDs) == 0 {
		return rrPlan{}, false
	}
	id := st.itemIDs[g.rng.Intn(len(st.itemIDs))]
	row := st.items[id]
	status := modelDerive(st.book, id).Status
	choices := randomIllegalEvents(row.Kind, status)
	if len(choices) == 0 {
		return rrPlan{}, false
	}
	ev := choices[g.rng.Intn(len(choices))]
	assignee, commit, base, branch, note := g.contentFor(ev)
	return g.recordPlan(rrActRecordOutOfOrder, g.caller(), ledgerRecordInput{
		Items:    []string{rrSprintID(id)},
		Event:    ev,
		Assignee: assignee,
		Commit:   commit,
		Base:     base,
		Branch:   branch,
		Note:     note,
	}), true
}

func (g *rrGen) prepareRecordBackfill(st rrDBState) (rrPlan, bool) {
	if g.warmupBackfill != 0 {
		mode := g.warmupBackfill
		g.warmupBackfill = 0
		if plan, ok := g.prepareTargetedBackfill(st, mode); ok {
			return plan, true
		}
	}
	type candidate struct {
		item   ItemID
		before EventID
	}
	var candidates []candidate
	for _, ev := range st.events {
		if ev.DeletedAt != nil || ev.Event == EventCreated {
			continue
		}
		if _, ok := st.items[ev.ItemID]; !ok {
			continue
		}
		candidates = append(candidates, candidate{item: ev.ItemID, before: ev.ID})
	}
	if len(candidates) == 0 {
		return rrPlan{}, false
	}
	c := candidates[g.rng.Intn(len(candidates))]
	row := st.items[c.item]
	choices := randomApplicableEvents(row.Kind)
	if len(choices) == 0 {
		return rrPlan{}, false
	}
	ev := choices[g.rng.Intn(len(choices))]
	assignee, commit, base, branch, note := g.contentFor(ev)
	in := ledgerRecordInput{
		Items:    []string{rrSprintID(c.item)},
		Event:    ev,
		Assignee: assignee,
		Commit:   commit,
		Base:     base,
		Branch:   branch,
		Note:     note,
		Before:   recBefore(c.before),
	}
	if g.rng.Intn(3) == 0 {
		in.Metrics = g.randomMetricsNonEmpty()
	}
	return g.recordPlan(rrActRecordBackfill, g.caller(), in), true
}

func (g *rrGen) prepareRecordDuplicate(st rrDBState) (rrPlan, bool) {
	type candidate struct {
		item ItemID
		row  eventRow
	}
	var candidates []candidate
	for _, id := range st.itemIDs {
		rows := st.eventsByItem[id]
		for i := len(rows) - 1; i >= 0; i-- {
			row := rows[i]
			if row.DeletedAt != nil || row.Event == EventCreated {
				continue
			}
			candidates = append(candidates, candidate{item: id, row: row})
			break
		}
	}
	if len(candidates) == 0 {
		return rrPlan{}, false
	}
	c := candidates[g.rng.Intn(len(candidates))]
	assignee := ""
	if c.row.Assignee != nil {
		assignee = g.env.sessionNameByID[*c.row.Assignee]
	}
	return rrPlan{
		kind: rrActRecordDuplicate,
		as:   g.caller(),
		tool: "record",
		args: ledgerRecordInput{
			Items:    []string{rrSprintID(c.item)},
			Event:    c.row.Event,
			Assignee: assignee,
			Commit:   c.row.Commit,
			Base:     c.row.Base,
			Branch:   c.row.Branch,
			Note:     c.row.Note,
		},
		expectSuccess:   true,
		expectDuplicate: true,
	}, true
}

func (g *rrGen) prepareRecordBatch(st rrDBState) (rrPlan, bool) {
	if len(st.itemIDs) < 2 {
		return rrPlan{}, false
	}
	var chosen []ItemID
	var ev Event
	var unitIDs []ItemID
	for _, id := range st.itemIDs {
		if st.items[id].Kind == KindUnit {
			unitIDs = append(unitIDs, id)
		}
	}
	if len(unitIDs) >= 2 && g.rng.Intn(2) == 0 {
		perm := append([]ItemID(nil), unitIDs...)
		g.rng.Shuffle(len(perm), func(i, j int) { perm[i], perm[j] = perm[j], perm[i] })
		n := 2
		if len(perm) >= 3 && g.rng.Intn(2) == 0 {
			n = 3
		}
		chosen = perm[:n]
		choices := randomApplicableEvents(KindUnit)
		ev = choices[g.rng.Intn(len(choices))]
	} else {
		perm := append([]ItemID(nil), st.itemIDs...)
		g.rng.Shuffle(len(perm), func(i, j int) { perm[i], perm[j] = perm[j], perm[i] })
		n := 2
		if len(perm) >= 3 && g.rng.Intn(2) == 0 {
			n = 3
		}
		chosen = perm[:n]
		evs := []Event{EventCompleted, EventWithdrawn, EventReopened}
		ev = evs[g.rng.Intn(len(evs))]
	}
	assignee, commit, base, branch, note := g.contentFor(ev)
	refs := make([]string, len(chosen))
	for i, id := range chosen {
		refs[i] = rrSprintID(id)
	}
	return g.recordPlan(rrActRecordBatch, g.caller(), ledgerRecordInput{
		Items:    refs,
		Event:    ev,
		Assignee: assignee,
		Commit:   commit,
		Base:     base,
		Branch:   branch,
		Note:     note,
	}), true
}

func (g *rrGen) prepareRecordInvalid(st rrDBState) (rrPlan, bool) {
	if g.warmupInvalid >= 0 {
		index := g.warmupInvalid
		g.warmupInvalid = -1
		if plan, ok := g.prepareTargetedInvalid(st, index); ok {
			return plan, true
		}
	}
	as := g.caller()
	ref := "999999"
	var firstItem ItemID
	hasItem := len(st.itemIDs) > 0
	if hasItem {
		firstItem = st.itemIDs[g.rng.Intn(len(st.itemIDs))]
		ref = rrSprintID(firstItem)
	}
	var builds []func() rrPlan
	add := func(build func() rrPlan) { builds = append(builds, build) }

	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{Items: []string{"999999"}, Event: EventCompleted})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{Items: []string{ref}, Event: EventCreated})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{Items: []string{ref}, Event: Event("bogus"), Note: "x"})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{Items: []string{ref}})
	})
	fieldCases := []ledgerRecordInput{
		{Items: []string{ref}, Event: EventDispatched},
		{Items: []string{ref}, Event: EventReplanned},
		{Items: []string{ref}, Event: EventSubmitted},
		{Items: []string{ref}, Event: EventReturned},
		{Items: []string{ref}, Event: EventBoarded, Branch: "b"},
		{Items: []string{ref}, Event: EventUnboarded},
		{Items: []string{ref}, Event: EventLanded},
		{Items: []string{ref}, Event: EventWithdrawn},
		{Items: []string{ref}, Event: EventReopened},
	}
	for i := range fieldCases {
		in := fieldCases[i]
		add(func() rrPlan {
			return g.invalidPlan(rrActRecordInvalid, as, "record", in)
		})
	}
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, "ghost", "record", ledgerRecordInput{Items: []string{ref}, Event: EventCompleted})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, "", "record", ledgerRecordInput{Items: []string{ref}, Event: EventCompleted})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
			Items: []string{ref}, Event: EventSubmitted, Commit: "xyz",
		})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
			Items: []string{ref}, Event: EventSubmitted, Commit: rrMissingCommit,
		})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
			Items: []string{ref}, Event: EventLanded, Commit: rrFullCommits[1], Base: "xyz",
		})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
			Items: []string{ref}, Event: EventCompleted, Before: recBefore(-1),
		})
	})
	add(func() rrPlan {
		value := 1.0
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
			Items:   []string{ref},
			Event:   EventCompleted,
			Metrics: []ledgerRecordMetric{{Name: "target-ci", Value: &value}},
		})
	})
	add(func() rrPlan {
		value := 1.0
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
			Items:   []string{ref},
			Event:   EventCompleted,
			Metrics: []ledgerRecordMetric{{Name: "Bad Name", Value: &value}},
		})
	})
	add(func() rrPlan {
		v1, v2 := 1.0, 2.0
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
			Items: []string{ref},
			Event: EventCompleted,
			Metrics: []ledgerRecordMetric{
				{Name: "tokens", Value: &v1},
				{Name: "tokens", Value: &v2},
			},
		})
	})
	add(func() rrPlan {
		value := -1.0
		return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
			Items:   []string{ref},
			Event:   EventCompleted,
			Metrics: []ledgerRecordMetric{{Name: "tokens", Value: &value}},
		})
	})
	var units []ItemID
	var tasks []ItemID
	var workItems []ItemID
	for _, id := range st.itemIDs {
		switch st.items[id].Kind {
		case KindUnit:
			units = append(units, id)
		case KindTask:
			tasks = append(tasks, id)
		case KindWorkItem:
			workItems = append(workItems, id)
		}
	}
	if len(tasks) > 0 {
		id := tasks[0]
		add(func() rrPlan {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items: []string{rrSprintID(id)}, Event: EventSubmitted, Commit: rrFullCommits[0],
			})
		})
	}
	if len(units) > 0 {
		id := units[g.rng.Intn(len(units))]
		itemRef := rrSprintID(id)
		add(func() rrPlan {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items: []string{itemRef}, Event: EventDispatched, Assignee: "ghost",
			})
		})
		add(func() rrPlan {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items: []string{itemRef}, Event: EventBoarded, Branch: "b",
				Commit: rrFullCommits[1], Base: rrFullCommits[2],
			})
		})
		add(func() rrPlan {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items: []string{itemRef}, Event: EventStarted, Before: recBefore(999999),
			})
		})
		for _, ev := range st.eventsByItem[id] {
			if ev.Event == EventCreated {
				created := ev.ID
				add(func() rrPlan {
					return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
						Items: []string{itemRef}, Event: EventStarted, Before: recBefore(created),
					})
				})
				break
			}
		}
	}
	for _, id := range append(append([]ItemID(nil), units...), workItems...) {
		itemRef := rrSprintID(id)
		var createdID EventID
		for _, ev := range st.eventsByItem[id] {
			if ev.Event == EventCreated {
				createdID = ev.ID
				break
			}
		}
		if createdID != 0 {
			add(func() rrPlan {
				return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
					Items: []string{itemRef}, Event: EventStarted, Before: recBefore(createdID),
				})
			})
			break
		}
	}
	if len(st.itemIDs) >= 2 {
		a, b := st.itemIDs[0], st.itemIDs[1]
		add(func() rrPlan {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items: []string{rrSprintID(a), rrSprintID(b)}, Event: EventCompleted, Note: "multi-before", Before: recBefore(1),
			})
		})
		add(func() rrPlan {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items:   []string{rrSprintID(a), rrSprintID(b)},
				Event:   EventCompleted,
				Note:    "multi-metrics",
				Metrics: g.randomMetricsNonEmpty(),
			})
		})
		add(func() rrPlan {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items: []string{rrSprintID(a), "999999"}, Event: EventCompleted, Note: "batch-bad",
			})
		})
		if len(units) >= 1 {
			var other ItemID
			for _, id := range st.itemIDs {
				if id != units[0] {
					other = id
					break
				}
			}
			if other != 0 && len(st.eventsByItem[other]) > 0 {
				beforeOther := st.eventsByItem[other][0].ID
				unitRef := rrSprintID(units[0])
				add(func() rrPlan {
					return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
						Items: []string{unitRef}, Event: EventStarted, Before: recBefore(beforeOther),
					})
				})
			}
		}
	}
	for _, ev := range st.events {
		if ev.DeletedAt == nil {
			continue
		}
		itemRef := rrSprintID(ev.ItemID)
		before := ev.ID
		add(func() rrPlan {
			return g.invalidPlan(rrActRecordInvalid, as, "record", ledgerRecordInput{
				Items: []string{itemRef}, Event: EventCompleted, Note: "deleted-before", Before: recBefore(before),
			})
		})
		break
	}
	if len(builds) == 0 {
		return rrPlan{}, false
	}
	return builds[g.rng.Intn(len(builds))](), true
}

func (g *rrGen) prepareDeleteValid(st rrDBState) (rrPlan, bool) {
	if g.warmupRestore == 3 {
		g.warmupRestore = 0
		if plan, ok := g.prepareRestoreDelete(st); ok {
			return plan, true
		}
	}
	type candidate struct {
		event eventRow
		score int
	}
	var candidates []candidate
	for _, ev := range st.events {
		if ev.DeletedAt != nil || ev.Event == EventCreated {
			continue
		}
		if ev.Event == EventLanded && ev.By == nil {
			continue
		}
		if g.env.referencedBefore[ev.ID] {
			continue
		}
		if _, ok := st.items[ev.ItemID]; !ok {
			continue
		}
		remaining := rrRemainingRows(st.eventsByItem[ev.ItemID], ev.ID)
		score := 0
		if rrStatusChangeCount(remaining) >= 2 {
			score = 1
			if rrHasBackfilledDispatchOrReopen(remaining) {
				score = 2
				if rrKeepsBackfillPattern(remaining) {
					score = 3
				}
			}
		}
		candidates = append(candidates, candidate{event: ev, score: score})
	}
	if len(candidates) == 0 {
		return rrPlan{}, false
	}
	best := 0
	for _, c := range candidates {
		if c.score > best {
			best = c.score
		}
	}
	selected := make([]candidate, 0, len(candidates))
	for _, c := range candidates {
		if c.score == best {
			selected = append(selected, c)
		}
	}
	ev := selected[g.rng.Intn(len(selected))].event
	return rrPlan{
		kind:          rrActDeleteValid,
		as:            g.caller(),
		tool:          "delete",
		args:          ledgerDeleteInput{Event: int64(ev.ID), Reason: fmt.Sprintf("delete-%d", g.nextReason())},
		expectSuccess: true,
		replayDelete:  true,
	}, true
}

func rrRemainingRows(rows []eventRow, deleted EventID) []eventRow {
	out := make([]eventRow, 0, len(rows))
	for _, row := range rows {
		if row.ID == deleted || row.DeletedAt != nil {
			continue
		}
		out = append(out, row)
	}
	return out
}

func rrStatusChangeCount(rows []eventRow) int {
	events := make([]bookEvent, len(rows))
	for i, row := range rows {
		events[i] = row.bookEvent()
	}
	changed := statusEvents(events)
	count := 0
	for _, flag := range changed {
		if flag {
			count++
		}
	}
	return count
}

func rrHasBackfilledDispatchOrReopen(rows []eventRow) bool {
	for _, row := range rows {
		if row.Backfilled && (row.Event == EventDispatched || row.Event == EventReopened) {
			return true
		}
	}
	return false
}

func rrKeepsBackfillPattern(rows []eventRow) bool {
	for i, backfilled := range rows {
		if !backfilled.Backfilled || (backfilled.Event != EventDispatched && backfilled.Event != EventReopened) {
			continue
		}
		for j := i + 1; j < len(rows); j++ {
			dispatched := rows[j]
			if dispatched.Backfilled || dispatched.Event != EventDispatched || dispatched.ID >= backfilled.ID {
				continue
			}
			for k := j + 1; k < len(rows); k++ {
				started := rows[k]
				if !started.Backfilled && started.Event == EventStarted && started.ID > backfilled.ID {
					return true
				}
			}
		}
	}
	return false
}

func (g *rrGen) prepareDeleteDuplicate(st rrDBState) (rrPlan, bool) {
	var deleted []eventRow
	for _, ev := range st.events {
		if ev.DeletedAt != nil {
			deleted = append(deleted, ev)
		}
	}
	if len(deleted) == 0 {
		return rrPlan{}, false
	}
	ev := deleted[g.rng.Intn(len(deleted))]
	reason := fmt.Sprintf("redelete-%d", g.nextReason())
	if reason == ev.DeleteReason {
		reason += "-again"
	}
	return rrPlan{
		kind:            rrActDeleteDuplicate,
		as:              g.caller(),
		tool:            "delete",
		args:            ledgerDeleteInput{Event: int64(ev.ID), Reason: reason},
		expectSuccess:   true,
		expectDuplicate: true,
	}, true
}

func (g *rrGen) prepareDeleteInvalid(st rrDBState) (rrPlan, bool) {
	as := g.caller()
	var builds []func() rrPlan
	add := func(build func() rrPlan) { builds = append(builds, build) }
	add(func() rrPlan {
		return g.invalidPlan(rrActDeleteInvalid, as, "delete", ledgerDeleteInput{Event: 0, Reason: "wrong"})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActDeleteInvalid, as, "delete", ledgerDeleteInput{Event: -3, Reason: "wrong"})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActDeleteInvalid, as, "delete", ledgerDeleteInput{Event: int64(st.maxEventID + 999), Reason: "wrong"})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActDeleteInvalid, as, "delete", ledgerDeleteInput{Event: int64(st.maxEventID + 999), Reason: "  "})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActDeleteInvalid, "ghost", "delete", ledgerDeleteInput{Event: 1, Reason: "wrong"})
	})
	add(func() rrPlan {
		return g.invalidPlan(rrActDeleteInvalid, "", "delete", ledgerDeleteInput{Event: 1, Reason: "wrong"})
	})
	for _, ev := range st.events {
		if ev.Event != EventCreated {
			continue
		}
		created := ev.ID
		add(func() rrPlan {
			return g.invalidPlan(rrActDeleteInvalid, as, "delete", ledgerDeleteInput{Event: int64(created), Reason: "wrong"})
		})
		break
	}
	if len(builds) == 0 {
		return rrPlan{}, false
	}
	return builds[g.rng.Intn(len(builds))](), true
}

func rrChangedForCall(plan rrPlan, out rrOutput, st rrDBState, env *rrEnv) (map[ItemID]cause, error) {
	changed := make(map[ItemID]cause)
	switch plan.tool {
	case "create":
		for _, item := range out.create.Items {
			if !item.Duplicate {
				changed[ItemID(item.ID)] = cause{Event: EventCreated}
			}
		}
	case "update":
		changed[ItemID(out.update.ID)] = cause{}
	case "record":
		in, ok := plan.args.(ledgerRecordInput)
		if !ok {
			return nil, fmt.Errorf("record plan has args %T", plan.args)
		}
		if in.Before != nil {
			before := EventID(*in.Before)
			env.referencedBefore[before] = true
			for _, rec := range out.record.Records {
				if !rec.Duplicate {
					env.backfilledBefore[EventID(rec.EventID)] = before
				}
			}
		}
		for _, rec := range out.record.Records {
			if !rec.Duplicate {
				changed[ItemID(rec.Item.ID)] = cause{Event: rec.Event}
			}
		}
	case "delete":
		in, ok := plan.args.(ledgerDeleteInput)
		if !ok {
			return nil, fmt.Errorf("delete plan has args %T", plan.args)
		}
		ev, ok := st.eventByID[EventID(in.Event)]
		if !ok {
			return nil, fmt.Errorf("deleted event %d is missing before the call", in.Event)
		}
		if !out.del.Duplicate {
			changed[ev.ItemID] = cause{Event: ev.Event, Deleted: true}
		}
	default:
		return nil, fmt.Errorf("unknown tool %q", plan.tool)
	}
	return changed, nil
}

func rrCheckNotDuplicate(plan rrPlan, out rrOutput) error {
	switch plan.tool {
	case "create":
		for _, item := range out.create.Items {
			if item.Duplicate {
				return fmt.Errorf("create item %d: duplicate = true, want false on first call", item.ID)
			}
		}
	case "record":
		for _, rec := range out.record.Records {
			if rec.Duplicate {
				return fmt.Errorf("record item %d event %d: duplicate = true, want false on first call", rec.Item.ID, rec.EventID)
			}
		}
	case "delete":
		if out.del.Duplicate {
			return fmt.Errorf("delete event: duplicate = true, want false on first call")
		}
	}
	return nil
}

func rrNoteOnlyRecord(env *rrEnv, st rrDBState, in ledgerRecordInput) bool {
	if len(in.Items) != 1 {
		return false
	}
	id, err := strconv.ParseInt(in.Items[0], 10, 64)
	if err != nil {
		return false
	}
	rows := st.eventsByItem[ItemID(id)]
	events := make([]bookEvent, len(rows))
	for i, row := range rows {
		events[i] = row.bookEvent()
	}
	changed := statusEvents(events)
	target := -1
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Deleted {
			continue
		}
		if ev.Event == in.Event {
			target = i
			break
		}
		if ev.By != 0 && changed[i] {
			break
		}
	}
	if target < 0 {
		return false
	}
	existing := events[target]
	assignee := session.SessionID(0)
	if in.Assignee != "" {
		assignee = env.sessionIDByName[in.Assignee]
	}
	if !sameCommitOrEmpty(existing.Commit, in.Commit) ||
		!sameCommitOrEmpty(existing.Base, in.Base) ||
		normalizedText(existing.Branch) != normalizedText(in.Branch) ||
		existing.Assignee != assignee {
		return false
	}
	return normalizedText(existing.Note) != normalizedText(in.Note)
}

func (env *rrEnv) observeRecordSuccess(st rrDBState, plan rrPlan, out rrOutput) {
	in, ok := plan.args.(ledgerRecordInput)
	if !ok {
		return
	}
	if strings.EqualFold(strings.TrimSpace(in.Commit), rrUnknownCommit) ||
		strings.EqualFold(strings.TrimSpace(in.Base), rrUnknownCommit) {
		env.coverage.unknownResolve++
	}
	if rrNoteOnlyRecord(env, st, in) {
		env.coverage.noteOnlyDiffs++
	}
	for _, rec := range out.record.Records {
		if rec.Duplicate {
			continue
		}
		env.coverage.recorded[rec.Event] = true
		if rec.Event == EventBoarded || (rec.Event == EventLanded && strings.TrimSpace(in.Base) != "") {
			var count int64
			if err := env.f.db.Model(&segmentCommitRow{}).Where("event_id = ?", rec.EventID).Count(&count).Error; err != nil {
				env.t.Errorf("counting segment commits for event %d: %v", rec.EventID, err)
				continue
			}
			if count > 0 {
				env.coverage.segments++
			}
		}
	}
}

func (env *rrEnv) observeDeleteSuccess(plan rrPlan, out rrOutput, after rrDBState) {
	in, ok := plan.args.(ledgerDeleteInput)
	if !ok {
		return
	}
	var item ItemID
	if ev, ok := after.eventByID[EventID(in.Event)]; ok {
		item = ev.ItemID
	} else {
		return
	}
	remaining := rrRemainingRows(after.eventsByItem[item], 0)
	if rrStatusChangeCount(remaining) < 2 {
		return
	}
	env.coverage.deletesWithTwo++
	if rrHasBackfilledDispatchOrReopen(remaining) {
		env.coverage.deletesWithBackfill++
	}
}

func rrCountsText(counts map[rrActionKind]int) string {
	kindList := make([]int, 0, len(counts))
	for kind := range counts {
		kindList = append(kindList, int(kind))
	}
	sort.Ints(kindList)
	parts := make([]string, 0, len(kindList))
	for _, k := range kindList {
		kind := rrActionKind(k)
		parts = append(parts, fmt.Sprintf("%s=%d", rrActionKindName(kind), counts[kind]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func rrExecutePlan(t *testing.T, env *rrEnv, plan rrPlan, stp *rrDBState, expect rrExpect) error {
	t.Helper()
	st := *stp
	beforeSeq := st.maxSeq
	beforeBook := st.book
	if !plan.expectSuccess {
		res, err := rrExecuteFailedCall(t, env, plan, func() toolResult {
			return env.invoke(t, plan, "")
		})
		if res.Code != "" {
			env.coverage.errorCodes[res.Code] = true
		}
		if err != nil {
			return err
		}
		after := rrLoadState(t, env.f)
		appended := rrDerivedChanges(rrChangesAfter(t, env.f.db, beforeSeq))
		env.coverage.observeChanges(appended)
		if err := rrCheckModel(after.book, beforeBook, map[ItemID]cause{}, appended, expect); err != nil {
			return err
		}
		*stp = after
		return nil
	}
	if plan.expectDuplicate {
		beforeDump := dbtest.Dump(t, env.f.db)
		res := env.invoke(t, plan, "")
		if res.Status < 200 || res.Status >= 300 {
			return fmt.Errorf("expected success, got status=%d code=%s body=%s", res.Status, res.Code, res.Body)
		}
		out, err := rrDecodeOutput(t, plan, res)
		if err != nil {
			return err
		}
		if dupErr := rrCheckDuplicateFlag(plan, out); dupErr != nil {
			return fmt.Errorf("initial call: %w", dupErr)
		}
		afterDump := dbtest.Dump(t, env.f.db)
		if afterDump != beforeDump {
			return fmt.Errorf("duplicate call changed the database\nbefore:\n%s\nafter:\n%s", beforeDump, afterDump)
		}
		changed, err := rrChangedForCall(plan, out, st, env)
		if err != nil {
			return err
		}
		after := rrLoadState(t, env.f)
		appended := rrDerivedChanges(rrChangesAfter(t, env.f.db, beforeSeq))
		env.coverage.observeChanges(appended)
		if err := rrCheckModel(after.book, beforeBook, changed, appended, expect); err != nil {
			return err
		}
		if err := rrRetryStability(t, env, plan, out, func() toolResult {
			return env.invoke(t, plan, "retry")
		}); err != nil {
			return err
		}
		*stp = after
		return nil
	}
	res := env.invoke(t, plan, "")
	if res.Status < 200 || res.Status >= 300 {
		return fmt.Errorf("expected success, got status=%d code=%s body=%s", res.Status, res.Code, res.Body)
	}
	out, err := rrDecodeOutput(t, plan, res)
	if err != nil {
		return err
	}
	if dupErr := rrCheckNotDuplicate(plan, out); dupErr != nil {
		return fmt.Errorf("initial call: %w", dupErr)
	}
	if plan.tool == "record" {
		env.observeRecordSuccess(st, plan, out)
	}
	changed, err := rrChangedForCall(plan, out, st, env)
	if err != nil {
		return err
	}
	after := rrLoadState(t, env.f)
	appended := rrDerivedChanges(rrChangesAfter(t, env.f.db, beforeSeq))
	env.coverage.observeChanges(appended)
	if plan.restoreEnded {
		env.coverage.restoreEnded++
	}
	if err := rrCheckModel(after.book, beforeBook, changed, appended, expect); err != nil {
		return err
	}
	if plan.tool == "delete" {
		env.observeDeleteSuccess(plan, out, after)
	}
	if err := rrRetryStability(t, env, plan, out, func() toolResult {
		return env.invoke(t, plan, "retry")
	}); err != nil {
		return err
	}
	if plan.replayDelete {
		if err := rrReplayAndCompare(t, env, rrReplayOptions{}); err != nil {
			return err
		}
	}
	*stp = after
	return nil
}

func rrRunSeed(t *testing.T, seed int64, steps int, expect rrExpect) (map[rrActionKind]int, rrCoverage, error) {
	t.Helper()
	env := newRREnv(t)
	gen := newRRGen(env, seed)
	st := rrLoadState(t, env.f)
	for step := 0; step < steps; step++ {
		gen.advanceClock()
		requested := gen.nextKind(step)
		plan, ok := gen.prepare(st, requested)
		if !ok {
			plan, ok = gen.fallback(st)
		}
		if !ok {
			return gen.counts, env.coverage, fmt.Errorf("seed=%d step=%d action=%s: no action could be prepared\ncalls:\n%s",
				seed, step, rrActionKindName(requested), rrCallLog(env))
		}
		gen.counts[plan.kind]++
		if err := rrExecutePlan(t, env, plan, &st, expect); err != nil {
			return gen.counts, env.coverage, fmt.Errorf("seed=%d step=%d action=%s: %w\ncalls:\n%s",
				seed, step, plan.displayName(), err, rrCallLog(env))
		}
	}
	return gen.counts, env.coverage, nil
}

func rrCheckAggregateCoverage(t *testing.T, counts map[rrActionKind]int, cov rrCoverage) {
	t.Helper()
	for _, kind := range rrRequiredActions {
		if counts[kind] == 0 {
			t.Errorf("action %s never ran across all seeds; counts=%s", rrActionKindName(kind), rrCountsText(counts))
		}
	}
	for _, event := range rrCoverageEvents {
		if !cov.recorded[event] {
			t.Errorf("event %s was never recorded successfully across all seeds", event)
		}
	}
	if cov.segments == 0 {
		t.Errorf("no successful record wrote segment commits")
	}
	if cov.unknownResolve == 0 {
		t.Errorf("no successful record used a commit resolved as unknown")
	}
	for _, code := range []apperr.Code{apperr.EventNotApplicable, apperr.UnknownSession, apperr.CommitNotFound} {
		if !cov.errorCodes[code] {
			t.Errorf("failed calls never returned error code %q", code)
		}
	}
	if cov.depMet == 0 || cov.depUnmet == 0 {
		t.Errorf("dependency changes appeared met=%d unmet=%d, want both", cov.depMet, cov.depUnmet)
	}
	if cov.deletesWithTwo < 3 {
		t.Errorf("valid deletes leaving two or more status changes = %d, want at least 3", cov.deletesWithTwo)
	}
	if cov.deletesWithBackfill < 1 {
		t.Errorf("valid deletes leaving a backfilled dispatch or reopen = %d, want at least 1", cov.deletesWithBackfill)
	}
	if cov.restoreEnded < 1 {
		t.Errorf("valid deletes restoring an ended item = %d, want at least 1", cov.restoreEnded)
	}
	if cov.noteOnlyDiffs < 1 {
		t.Errorf("successful records differing from the nearest same-kind event only in note = %d, want at least 1", cov.noteOnlyDiffs)
	}
}

// TestRecordRandomCombination drives the create, update, record and delete
// tools with random valid and invalid calls and compares the database against
// the naive model after every call.
func TestRecordRandomCombination(t *testing.T) {
	t.Parallel()
	steps := rrStepsPerSeed()
	var mu sync.Mutex
	totalCounts := make(map[rrActionKind]int)
	totalCoverage := newRRCoverage()
	for _, seed := range rrSeeds {
		seed := seed
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			counts, cov, err := rrRunSeed(t, seed, steps, rrDefaultExpect())
			mu.Lock()
			for kind, count := range counts {
				totalCounts[kind] += count
			}
			totalCoverage.merge(cov)
			mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Cleanup(func() {
		mu.Lock()
		counts := make(map[rrActionKind]int, len(totalCounts))
		for kind, count := range totalCounts {
			counts[kind] = count
		}
		cov := newRRCoverage()
		cov.merge(totalCoverage)
		mu.Unlock()
		rrCheckAggregateCoverage(t, counts, cov)
	})
}

// TestRecordRandomControlDerive checks that the model comparison reports a
// status rule removed from the naive model.
func TestRecordRandomControlDerive(t *testing.T) {
	t.Parallel()
	env := newRREnv(t)
	unit := rrCreateUnitForControl(t, env, "unit")
	before := rrLoadState(t, env.f)
	plan := rrPlan{
		kind:          rrActRecordValid,
		as:            "engineer-1",
		tool:          "record",
		args:          ledgerRecordInput{Items: []string{rrSprintID(unit)}, Event: EventReplanned, Note: "plan"},
		expectSuccess: true,
	}
	rrMustInvokeForControl(t, env, plan)
	after := rrLoadState(t, env.f)
	changed := map[ItemID]cause{unit: {Event: EventReplanned}}
	appended := rrDerivedChanges(rrChangesAfter(t, env.f.db, before.maxSeq))
	rules := modelDefaultRules()
	rules.replannedChangesStatus = true
	expect := rrExpect{
		derive: func(b book, id ItemID) derived { return modelDeriveWithRules(b, id, rules) },
		diff:   modelDiff,
	}
	err := rrCheckModel(after.book, before.book, changed, appended, expect)
	if err == nil || !strings.Contains(err.Error(), "derive") {
		t.Fatalf("derive control: check error = %v, want a derive mismatch", err)
	}
}

// TestRecordRandomControlDiff checks that the model comparison reports a rule
// removed from the naive change model.
func TestRecordRandomControlDiff(t *testing.T) {
	t.Parallel()
	env := newRREnv(t)
	a := rrCreateUnitForControl(t, env, "waited")
	b := rrCreateUnitForControl(t, env, "waiter")
	dep := dependencyRow{ItemID: b, DependsOn: a, Until: EventStarted, Blocks: StepStart, Reason: "dep"}
	if err := env.f.db.Create(&dep).Error; err != nil {
		t.Fatalf("creating control dependency: %v", err)
	}
	before := rrLoadState(t, env.f)
	plan := rrPlan{
		kind:          rrActRecordValid,
		as:            "engineer-1",
		tool:          "record",
		args:          ledgerRecordInput{Items: []string{rrSprintID(a)}, Event: EventStarted, Branch: "branch", Note: "start"},
		expectSuccess: true,
	}
	rrMustInvokeForControl(t, env, plan)
	after := rrLoadState(t, env.f)
	changed := map[ItemID]cause{a: {Event: EventStarted}}
	appended := rrDerivedChanges(rrChangesAfter(t, env.f.db, before.maxSeq))
	rules := modelDefaultRules()
	rules.swapDependencyChanges = true
	expect := rrExpect{
		derive: modelDerive,
		diff: func(before, after book, changed map[ItemID]cause) []Change {
			return modelDiffWithRules(before, after, changed, rules)
		},
	}
	err := rrCheckModel(after.book, before.book, changed, appended, expect)
	if err == nil || !strings.Contains(err.Error(), "derived changes") {
		t.Fatalf("diff control: check error = %v, want a derived changes mismatch", err)
	}
}

// TestRecordRandomControlFailedCall checks that a write injected into a failed
// call is reported by the dump comparison.
func TestRecordRandomControlFailedCall(t *testing.T) {
	t.Parallel()
	env := newRREnv(t)
	unit := rrCreateUnitForControl(t, env, "unit")
	plan := rrPlan{
		kind:          rrActDeleteInvalid,
		as:            "engineer-1",
		tool:          "delete",
		args:          ledgerDeleteInput{Event: 0, Reason: "wrong"},
		expectSuccess: false,
	}
	_, err := rrExecuteFailedCall(t, env, plan, func() toolResult {
		res := env.invoke(t, plan, "control-failed")
		if err := env.f.db.Model(&itemRow{}).Where("id = ?", unit).Update("title", "tampered").Error; err != nil {
			t.Fatalf("injecting failed-call write: %v", err)
		}
		return res
	})
	if err == nil || !strings.Contains(err.Error(), "failed call changed") {
		t.Fatalf("failed-call control: check error = %v, want a changed database", err)
	}
}

// TestRecordRandomControlRetry checks that an extra change appended during a
// retry is reported.
func TestRecordRandomControlRetry(t *testing.T) {
	t.Parallel()
	env := newRREnv(t)
	unit := rrCreateUnitForControl(t, env, "unit")
	plan := rrPlan{
		kind:          rrActRecordValid,
		as:            "engineer-1",
		tool:          "record",
		args:          ledgerRecordInput{Items: []string{rrSprintID(unit)}, Event: EventCompleted, Note: "done"},
		expectSuccess: true,
	}
	first := rrMustInvokeForControl(t, env, plan)
	err := rrRetryStability(t, env, plan, first, func() toolResult {
		res := env.invoke(t, plan, "control-retry")
		if err := env.f.db.Create(&changeRow{
			ProjectID: env.projects[0].id,
			Kind:      ChangeItemUpdated,
			At:        env.f.clock.Now(),
			Data:      `{"fields":["title"]}`,
		}).Error; err != nil {
			t.Fatalf("injecting retry write: %v", err)
		}
		return res
	})
	if err == nil || !strings.Contains(err.Error(), "changes") {
		t.Fatalf("retry control: check error = %v, want appended changes", err)
	}
}

// TestRecordRandomControlDeleteReplay checks the delete-and-replay comparison
// against a comparison that keeps the deleted event and against each compared
// part of the replay.
func TestRecordRandomControlDeleteReplay(t *testing.T) {
	t.Parallel()
	env := newRREnv(t)
	unit := rrCreateUnitForControl(t, env, "replayed")
	dispatchPlan := rrPlan{
		kind: rrActRecordValid,
		as:   "architect-a",
		tool: "record",
		args: ledgerRecordInput{
			Items:    []string{rrSprintID(unit)},
			Event:    EventDispatched,
			Assignee: "engineer-1",
			Note:     "dispatch",
			Metrics:  []ledgerRecordMetric{rrMetricForControl("tokens", 42)},
		},
		expectSuccess: true,
	}
	dispatch := rrMustInvokeForControl(t, env, dispatchPlan)
	startPlan := rrPlan{
		kind:          rrActRecordValid,
		as:            "engineer-1",
		tool:          "record",
		args:          ledgerRecordInput{Items: []string{rrSprintID(unit)}, Event: EventStarted, Branch: "work", Note: "start"},
		expectSuccess: true,
	}
	started := rrMustInvokeForControl(t, env, startPlan)
	if len(dispatch.record.Records) != 1 || len(started.record.Records) != 1 {
		t.Fatalf("control records = %d/%d, want 1 each", len(dispatch.record.Records), len(started.record.Records))
	}
	startID := started.record.Records[0].EventID
	deletePlan := rrPlan{
		kind:          rrActDeleteValid,
		as:            "engineer-1",
		tool:          "delete",
		args:          ledgerDeleteInput{Event: int64(startID), Reason: "started by mistake"},
		expectSuccess: true,
	}
	deleted := rrMustInvokeForControl(t, env, deletePlan)
	if deleted.del.Duplicate {
		t.Fatalf("control delete was reported as duplicate")
	}
	orig, replay := rrReplaySnapshots(t, env, rrReplayOptions{})
	if err := rrCompareReplay(orig, replay); err != nil {
		t.Fatalf("normal delete replay comparison: %v", err)
	}

	_, withDeleted := rrReplaySnapshots(t, env, rrReplayOptions{includeDeleted: EventID(startID)})
	if err := rrCompareReplay(orig, withDeleted); err == nil {
		t.Fatalf("include-deleted control: replay comparison did not report an error")
	}

	badDerived := rrCloneSnapshot(replay)
	badDerived.derived[unit] = derived{}
	if err := rrCompareReplay(orig, badDerived); err == nil {
		t.Fatalf("derived control: replay comparison did not report an error")
	}

	if len(replay.copies) == 0 {
		t.Fatalf("replay snapshot has no item copies")
	}
	badCopies := rrCloneSnapshot(replay)
	badCopies.copies[0].Branch = "stale-branch"
	if err := rrCompareReplay(orig, badCopies); err == nil {
		t.Fatalf("item copy control: replay comparison did not report an error")
	}

	if len(replay.metrics) == 0 {
		t.Fatalf("replay snapshot has no metrics")
	}
	badMetrics := rrCloneSnapshot(replay)
	badMetrics.metrics = badMetrics.metrics[1:]
	if err := rrCompareReplay(orig, badMetrics); err == nil {
		t.Fatalf("metrics control: replay comparison did not report an error")
	}
}

func rrCreateUnitForControl(t *testing.T, env *rrEnv, title string) ItemID {
	t.Helper()
	projectName := env.projects[0].name
	plan := rrPlan{
		kind:          rrActCreateNew,
		as:            "architect-a",
		tool:          "create",
		args:          ledgerCreateInput{Project: &projectName, Items: []ledgerCreateItemInput{{Kind: string(KindUnit), Title: title}}},
		expectSuccess: true,
	}
	out := rrMustInvokeForControl(t, env, plan)
	if len(out.create.Items) != 1 {
		t.Fatalf("control create returned %d items, want 1", len(out.create.Items))
	}
	return ItemID(out.create.Items[0].ID)
}

func rrMustInvokeForControl(t *testing.T, env *rrEnv, plan rrPlan) rrOutput {
	t.Helper()
	res := env.invoke(t, plan, "control")
	if res.Status < 200 || res.Status >= 300 {
		t.Fatalf("control call failed: status=%d code=%s body=%s", res.Status, res.Code, res.Body)
	}
	out, err := rrDecodeOutput(t, plan, res)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func rrMetricForControl(name string, value float64) ledgerRecordMetric {
	v := value
	return ledgerRecordMetric{Name: name, Value: &v}
}

type rrItemCopy struct {
	ID       ItemID
	Branch   string
	Assignee session.SessionID
}

type rrMetricView struct {
	Project  external.ProjectID
	Item     ItemID
	HasItem  bool
	Event    EventID
	HasEvent bool
	Name     string
	Value    float64
	At       time.Time
}

type rrReplaySnapshot struct {
	derived map[ItemID]derived
	copies  []rrItemCopy
	metrics []rrMetricView
}

type rrReplayOptions struct {
	includeDeleted EventID
}

func rrCloneSnapshot(s rrReplaySnapshot) rrReplaySnapshot {
	out := rrReplaySnapshot{
		derived: make(map[ItemID]derived, len(s.derived)),
		copies:  append([]rrItemCopy(nil), s.copies...),
		metrics: append([]rrMetricView(nil), s.metrics...),
	}
	for id, d := range s.derived {
		out.derived[id] = d
	}
	return out
}

func rrSnapshotOf(t *testing.T, f *fixture, eventRemap map[EventID]EventID) rrReplaySnapshot {
	t.Helper()
	b := rrLoadBook(t, f)
	snap := rrReplaySnapshot{derived: make(map[ItemID]derived, len(b.Items))}
	for id := range b.Items {
		snap.derived[id] = rrNormalizeDerived(derive(b, id))
	}
	var itemRows []itemRow
	if err := f.db.Order("id ASC").Find(&itemRows).Error; err != nil {
		t.Fatalf("ledger random: loading item copies: %v", err)
	}
	for _, row := range itemRows {
		assignee := session.SessionID(0)
		if row.Assignee != nil {
			assignee = *row.Assignee
		}
		snap.copies = append(snap.copies, rrItemCopy{ID: row.ID, Branch: row.Branch, Assignee: assignee})
	}
	var metricRows []metricRow
	if err := f.db.Find(&metricRows).Error; err != nil {
		t.Fatalf("ledger random: loading metrics: %v", err)
	}
	for _, row := range metricRows {
		view := rrMetricView{
			Project: row.ProjectID,
			Name:    row.Name,
			Value:   row.Value,
			At:      row.At.UTC().Round(0),
		}
		if row.ItemID != nil {
			view.Item = *row.ItemID
			view.HasItem = true
		}
		if row.EventID != nil {
			eventID := *row.EventID
			if eventRemap != nil {
				if mapped, ok := eventRemap[eventID]; ok {
					eventID = mapped
				}
			}
			view.Event = eventID
			view.HasEvent = true
		}
		snap.metrics = append(snap.metrics, view)
	}
	sort.Slice(snap.metrics, func(i, j int) bool {
		a, b := snap.metrics[i], snap.metrics[j]
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		if a.HasItem != b.HasItem {
			return !a.HasItem
		}
		if a.Item != b.Item {
			return a.Item < b.Item
		}
		if a.HasEvent != b.HasEvent {
			return !a.HasEvent
		}
		if a.Event != b.Event {
			return a.Event < b.Event
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Value != b.Value {
			return a.Value < b.Value
		}
		return a.At.Before(b.At)
	})
	return snap
}

func rrCompareReplay(orig, replay rrReplaySnapshot) error {
	ids := make([]ItemID, 0, len(orig.derived)+len(replay.derived))
	seen := make(map[ItemID]bool)
	for id := range orig.derived {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for id := range replay.derived {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		got, ok := orig.derived[id]
		want, wantOK := replay.derived[id]
		if ok != wantOK {
			return fmt.Errorf("replay derive item %d: original has=%t, replay has=%t", id, ok, wantOK)
		}
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("replay derive item %d: original %+v, replay %+v", id, got, want)
		}
	}
	if !reflect.DeepEqual(orig.copies, replay.copies) {
		return fmt.Errorf("replay item copies: original %+v, replay %+v", orig.copies, replay.copies)
	}
	if !reflect.DeepEqual(orig.metrics, replay.metrics) {
		return fmt.Errorf("replay metrics: original %+v, replay %+v", orig.metrics, replay.metrics)
	}
	return nil
}

func rrReplayItemOrder(rows []itemRow) []itemRow {
	byID := make(map[ItemID]itemRow, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	visited := make(map[ItemID]bool, len(rows))
	out := make([]itemRow, 0, len(rows))
	var visit func(ItemID)
	visit = func(id ItemID) {
		if visited[id] {
			return
		}
		row, ok := byID[id]
		if !ok {
			return
		}
		visited[id] = true
		if row.Parent != nil && *row.Parent != 0 {
			visit(*row.Parent)
		}
		out = append(out, row)
	}
	for _, row := range rows {
		visit(row.ID)
	}
	return out
}

func rrReplaySnapshots(t *testing.T, env *rrEnv, opts rrReplayOptions) (rrReplaySnapshot, rrReplaySnapshot) {
	t.Helper()
	var itemRows []itemRow
	if err := env.f.db.Order("id ASC").Find(&itemRows).Error; err != nil {
		t.Fatalf("ledger random: loading replay items: %v", err)
	}
	var eventRows []eventRow
	if err := env.f.db.Order("id ASC").Find(&eventRows).Error; err != nil {
		t.Fatalf("ledger random: loading replay events: %v", err)
	}
	var depRows []dependencyRow
	if err := env.f.db.Find(&depRows).Error; err != nil {
		t.Fatalf("ledger random: loading replay dependencies: %v", err)
	}
	var eventMetrics []metricRow
	if err := env.f.db.Where("event_id IS NOT NULL").Find(&eventMetrics).Error; err != nil {
		t.Fatalf("ledger random: loading event metrics: %v", err)
	}
	metricsByEvent := make(map[EventID][]metricRow)
	for _, row := range eventMetrics {
		if row.EventID == nil {
			continue
		}
		metricsByEvent[*row.EventID] = append(metricsByEvent[*row.EventID], row)
	}
	var allChanges []changeRow
	if err := env.f.db.Order("seq ASC").Find(&allChanges).Error; err != nil {
		t.Fatalf("ledger random: loading replay changes: %v", err)
	}
	type planUpdate struct {
		itemID  ItemID
		seq     int64
		project external.ProjectID
		parent  bool
		deps    bool
	}
	itemByID := make(map[ItemID]itemRow, len(itemRows))
	for _, item := range itemRows {
		itemByID[item.ID] = item
	}
	createdEvent := make(map[ItemID]EventID, len(itemRows))
	for _, ev := range eventRows {
		if ev.Event != EventCreated {
			continue
		}
		if current, ok := createdEvent[ev.ItemID]; !ok || ev.ID < current {
			createdEvent[ev.ItemID] = ev.ID
		}
	}
	eventSeq := make(map[EventID]int64, len(eventRows))
	var planUpdates []planUpdate
	for _, change := range allChanges {
		switch change.Kind {
		case ChangeEvent:
			if change.Ref != nil {
				eventSeq[EventID(*change.Ref)] = change.Seq
			}
		case ChangeItemUpdated:
			if change.ItemID == nil {
				continue
			}
			item, ok := itemByID[*change.ItemID]
			if !ok {
				continue
			}
			var data ItemUpdatedData
			if err := json.Unmarshal([]byte(change.Data), &data); err != nil {
				t.Fatalf("ledger random: decoding item update %d: %v", change.Seq, err)
			}
			update := planUpdate{itemID: item.ID, seq: change.Seq, project: item.ProjectID}
			for _, field := range data.Fields {
				switch field {
				case "parent":
					update.parent = true
				case "dependencies":
					update.deps = true
				}
			}
			if update.parent || update.deps {
				planUpdates = append(planUpdates, update)
			}
		}
	}
	planMetricNames := []string{planWorkItemsMetricName, planLongestChainMetricName, planFirstBatchMetricName}
	planMetricNameSet := map[string]bool{
		planWorkItemsMetricName:    true,
		planLongestChainMetricName: true,
		planFirstBatchMetricName:   true,
	}
	// planRecomputable reports whether replaying the event sees the same work items and dependencies as its original recording.
	planRecomputable := func(row eventRow) bool {
		if row.Event != EventDispatched && row.Event != EventReplanned {
			return true
		}
		unit, ok := itemByID[row.ItemID]
		if !ok {
			return false
		}
		if unit.Kind != KindUnit {
			return true
		}
		seq, ok := eventSeq[row.ID]
		if !ok {
			return false
		}
		for _, item := range itemRows {
			if item.Kind != KindWorkItem || item.ProjectID != unit.ProjectID {
				continue
			}
			if item.Parent == nil || *item.Parent != unit.ID {
				continue
			}
			if created, ok := createdEvent[item.ID]; !ok || created > row.ID {
				return false
			}
		}
		for _, update := range planUpdates {
			if update.seq <= seq || update.project != unit.ProjectID {
				continue
			}
			item, ok := itemByID[update.itemID]
			if !ok || item.Kind != KindWorkItem {
				continue
			}
			if update.parent || update.deps {
				return false
			}
		}
		for _, ev := range eventRows {
			if ev.DeletedAt == nil || ev.ID > row.ID {
				continue
			}
			item, ok := itemByID[ev.ItemID]
			if ok && item.Kind == KindWorkItem && item.ProjectID == unit.ProjectID {
				return false
			}
		}
		return true
	}
	requirePlanRows := func(label string, eventID EventID, event Event, rows []metricRow) map[string]metricRow {
		t.Helper()
		wantCount := 0
		if event == EventDispatched || event == EventReplanned {
			wantCount = len(planMetricNames)
		}
		if len(rows) != wantCount {
			t.Fatalf("ledger random: %s event %d (%s) plan metrics = %+v, want %d", label, eventID, event, rows, wantCount)
		}
		out := make(map[string]metricRow, len(rows))
		for _, row := range rows {
			if !planMetricNameSet[row.Name] {
				t.Fatalf("ledger random: %s event %d (%s) has unexpected plan metric %q", label, eventID, event, row.Name)
			}
			if _, exists := out[row.Name]; exists {
				t.Fatalf("ledger random: %s event %d (%s) repeats plan metric %q", label, eventID, event, row.Name)
			}
			out[row.Name] = row
		}
		return out
	}

	rf := newRRReplayFixture(t, env)
	err := dbtx.Write(t.Context(), rf.db, func(tx *gorm.DB) error {
		for _, row := range rrReplayItemOrder(itemRows) {
			clone := itemRow{
				ID:        row.ID,
				ProjectID: row.ProjectID,
				Kind:      row.Kind,
				Title:     row.Title,
			}
			if row.Parent != nil {
				p := *row.Parent
				clone.Parent = &p
			}
			if row.Issue != nil {
				issue := *row.Issue
				clone.Issue = &issue
			}
			if row.Owner != nil {
				owner := *row.Owner
				clone.Owner = &owner
			}
			if err := tx.Create(&clone).Error; err != nil {
				return err
			}
		}
		for _, row := range depRows {
			dep := row
			if err := tx.Create(&dep).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ledger random: seeding replay database: %v", err)
	}

	oldToNew := make(map[EventID]EventID)
	newToOld := make(map[EventID]EventID)
	for _, row := range eventRows {
		if row.DeletedAt != nil && row.ID != opts.includeDeleted {
			continue
		}
		var beforeNew EventID
		if row.Backfilled {
			beforeOld, ok := env.backfilledBefore[row.ID]
			if !ok {
				t.Fatalf("ledger random: replay event %d is backfilled but has no recorded before", row.ID)
			}
			var found bool
			beforeNew, found = oldToNew[beforeOld]
			if !found {
				t.Fatalf("ledger random: replay event %d before %d is not replayed yet", row.ID, beforeOld)
			}
		}
		at := row.At.UTC()
		now := rf.clock.Now()
		if at.Before(now) {
			t.Fatalf("ledger random: replay event %d at %v is before clock %v", row.ID, at, now)
		}
		rf.clock.Advance(at.Sub(now))
		asName := ""
		if row.By != nil {
			asName = env.sessionNameByID[*row.By]
		}
		var assignee session.SessionID
		if row.Assignee != nil {
			assignee = *row.Assignee
		}
		newID := rf.event(t, asName, newEvent{
			Item:     row.ItemID,
			Event:    row.Event,
			Commit:   row.Commit,
			Base:     row.Base,
			Branch:   row.Branch,
			Note:     row.Note,
			Assignee: assignee,
			Before:   beforeNew,
		})
		oldToNew[row.ID] = newID
		newToOld[newID] = row.ID

		var originalPlanRows, originalOtherRows []metricRow
		for _, m := range metricsByEvent[row.ID] {
			if planMetricNameSet[m.Name] {
				originalPlanRows = append(originalPlanRows, m)
			} else {
				originalOtherRows = append(originalOtherRows, m)
			}
		}
		originalPlan := requirePlanRows("original", row.ID, row.Event, originalPlanRows)
		var replayedPlanRows []metricRow
		if err := rf.db.Where("event_id = ? AND name IN ?", int64(newID), planMetricNames).
			Order("name ASC").Find(&replayedPlanRows).Error; err != nil {
			t.Fatalf("ledger random: loading replay plan metrics for event %d: %v", newID, err)
		}
		replayedPlan := requirePlanRows("replay", newID, row.Event, replayedPlanRows)
		recomputable := planRecomputable(row)
		if recomputable && (row.Event == EventDispatched || row.Event == EventReplanned) {
			var expectedCounts planSizeCounts
			err := dbtx.Read(t.Context(), rf.db, func(tx *gorm.DB) error {
				w := &writer{s: rf.svc, tx: tx, at: rf.clock.Now()}
				var planErr error
				expectedCounts, planErr = w.planSize(itemByID[row.ItemID])
				return planErr
			})
			if err != nil {
				t.Fatalf("ledger random: computing expected plan size for event %d: %v", row.ID, err)
			}
			expectedValues := map[string]float64{
				planWorkItemsMetricName:    float64(expectedCounts.workItems),
				planLongestChainMetricName: float64(expectedCounts.longestChain),
				planFirstBatchMetricName:   float64(expectedCounts.firstBatch),
			}
			for _, name := range planMetricNames {
				original := originalPlan[name]
				replayed := replayedPlan[name]
				sameItem := (original.ItemID == nil) == (replayed.ItemID == nil) &&
					(original.ItemID == nil || *original.ItemID == *replayed.ItemID)
				if replayed.ProjectID != original.ProjectID || !sameItem ||
					replayed.Value != original.Value || !replayed.At.Equal(original.At) {
					t.Fatalf("ledger random: replay event %d (%s) plan metric %s = %+v, want %+v",
						row.ID, row.Event, name, replayed, original)
				}
				if replayed.Value != expectedValues[name] {
					t.Fatalf("ledger random: replay event %d (%s) plan metric %s = %v, want %v",
						row.ID, row.Event, name, replayed.Value, expectedValues[name])
				}
			}
		}
		copyRows := originalOtherRows
		if row.Event == EventDispatched || row.Event == EventReplanned {
			if !recomputable {
				if err := rf.db.Where("event_id = ? AND name IN ?", int64(newID), planMetricNames).
					Delete(&metricRow{}).Error; err != nil {
					t.Fatalf("ledger random: removing replay plan metrics for event %d: %v", newID, err)
				}
				copyRows = metricsByEvent[row.ID]
			}
		}
		if len(copyRows) > 0 {
			copies := make([]metricRow, 0, len(copyRows))
			for _, m := range copyRows {
				mc := metricRow{ProjectID: m.ProjectID, Name: m.Name, Value: m.Value, At: m.At}
				if m.ItemID != nil {
					itemID := *m.ItemID
					mc.ItemID = &itemID
				}
				eventID := newID
				mc.EventID = &eventID
				copies = append(copies, mc)
			}
			if err := rf.db.Create(&copies).Error; err != nil {
				t.Fatalf("ledger random: copying replay metrics: %v", err)
			}
		}
	}
	orig := rrSnapshotOf(t, env.f, nil)
	replay := rrSnapshotOf(t, rf, newToOld)
	return orig, replay
}

func rrReplayAndCompare(t *testing.T, env *rrEnv, opts rrReplayOptions) error {
	t.Helper()
	orig, replay := rrReplaySnapshots(t, env, opts)
	return rrCompareReplay(orig, replay)
}
