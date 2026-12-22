package ledger

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

// TestChunkWriteEndServiceWaitsOverVariableLimit checks ending service waits
// when the item ID list exceeds SQLite's bound-variable limit.
func TestChunkWriteEndServiceWaitsOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	const count = 33000
	at := f.clock.Now()
	started := at.Add(-time.Minute)
	ids := make([]ItemID, count)
	for i := range ids {
		ids[i] = ItemID(i + 1)
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := chunkInsertRows(tx, "items", "id, project_id, kind, title", 4, count, func(i int) []any {
			return []any{int64(i + 1), int64(project), string(KindUnit), fmt.Sprintf("item-%d", i+1)}
		}); err != nil {
			return err
		}
		waitItems := []ItemID{1, 10000, 10001, count}
		rows := make([]waitRow, len(waitItems))
		for i, item := range waitItems {
			rows[i] = waitRow{
				ProjectID: project, ItemID: &item, Kind: WaitExternal,
				Reason: "wait", StartedAt: started, StartedBy: 1,
			}
		}
		return tx.Create(&rows).Error
	}); err != nil {
		t.Fatalf("seeding waits: %v", err)
	}

	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		w := &writer{s: f.svc, tx: tx, at: at, state: newWriteState()}
		return w.endServiceWaits(ids, nil)
	}); err != nil {
		t.Fatalf("endServiceWaits over variable limit: %v", err)
	}
	var waits []waitRow
	if err := f.db.Order("id ASC").Find(&waits).Error; err != nil {
		t.Fatalf("reading waits: %v", err)
	}
	if len(waits) != 4 {
		t.Fatalf("waits = %d, want 4", len(waits))
	}
	for _, wait := range waits {
		if wait.EndedAt == nil || !wait.EndedAt.Equal(at) || wait.EndedHow == nil || *wait.EndedHow != "service" {
			t.Fatalf("wait %d = %+v, want ended as service at %v", wait.ID, wait, at)
		}
	}
}

// TestChunkWriteTouchOverVariableLimit checks touch loads items and waiters
// across chunks above SQLite's bound-variable limit.
func TestChunkWriteTouchOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	const count = 33000
	const waiterID = ItemID(count + 1)
	at := f.clock.Now()
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := chunkInsertRows(tx, "items", "id, project_id, kind, title", 4, count+1, func(i int) []any {
			return []any{int64(i + 1), int64(project), string(KindUnit), fmt.Sprintf("item-%d", i+1)}
		}); err != nil {
			return err
		}
		return tx.Create(&dependencyRow{
			ItemID: waiterID, DependsOn: ItemID(count), Until: EventStarted,
			Blocks: StepStart, Reason: "wait",
		}).Error
	}); err != nil {
		t.Fatalf("seeding touch data: %v", err)
	}
	ids := make([]ItemID, count)
	for i := range ids {
		ids[i] = ItemID(i + 1)
	}

	ws := newWriteState()
	for _, id := range ids[:count-1] {
		ws.affected[id] = true
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		w := &writer{s: f.svc, tx: tx, at: at, state: ws}
		return w.touch(ids...)
	}); err != nil {
		t.Fatalf("touch over variable limit: %v", err)
	}
	if !ws.affected[ItemID(count)] || !ws.affected[waiterID] {
		t.Fatalf("touch affected last item %d = %v and waiter %d = %v, want both true",
			ItemID(count), ws.affected[ItemID(count)], waiterID, ws.affected[waiterID])
	}
	if _, ok := ws.before.Items[ItemID(count)]; !ok {
		t.Fatalf("touch did not load item %d into before book", ItemID(count))
	}
	if _, ok := ws.before.Items[waiterID]; !ok {
		t.Fatalf("touch did not load waiter %d into before book", waiterID)
	}
}

// TestChunkWriteBoundaryMerge checks touch and wait closing merge results on
// both sides of the 10000/10001 chunk boundary.
func TestChunkWriteBoundaryMerge(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	const count = 10001
	const waiterID = ItemID(count + 1)
	at := f.clock.Now()
	started := at.Add(-time.Minute)
	ids := make([]ItemID, count)
	for i := range ids {
		ids[i] = ItemID(i + 1)
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := chunkInsertRows(tx, "items", "id, project_id, kind, title", 4, count+1, func(i int) []any {
			return []any{int64(i + 1), int64(project), string(KindUnit), fmt.Sprintf("item-%d", i+1)}
		}); err != nil {
			return err
		}
		if err := tx.Create(&dependencyRow{
			ItemID: waiterID, DependsOn: ItemID(count), Until: EventStarted,
			Blocks: StepStart, Reason: "wait",
		}).Error; err != nil {
			return err
		}
		waitItems := []ItemID{10000, 10001}
		rows := make([]waitRow, len(waitItems))
		for i, item := range waitItems {
			rows[i] = waitRow{
				ProjectID: project, ItemID: &item, Kind: WaitExternal,
				Reason: "wait", StartedAt: started, StartedBy: 1,
			}
		}
		return tx.Create(&rows).Error
	}); err != nil {
		t.Fatalf("seeding boundary data: %v", err)
	}

	ws := newWriteState()
	for _, id := range ids[:9999] {
		ws.affected[id] = true
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		w := &writer{s: f.svc, tx: tx, at: at, state: ws}
		if err := w.endServiceWaits(ids, nil); err != nil {
			return err
		}
		return w.touch(ids...)
	}); err != nil {
		t.Fatalf("boundary write helpers: %v", err)
	}
	for _, id := range []ItemID{10000, 10001, waiterID} {
		if !ws.affected[id] {
			t.Fatalf("touch affected item %d = false, want true", id)
		}
		if _, ok := ws.before.Items[id]; !ok {
			t.Fatalf("touch before book missing item %d", id)
		}
	}
	var waits []waitRow
	if err := f.db.Order("id ASC").Find(&waits).Error; err != nil {
		t.Fatalf("reading waits: %v", err)
	}
	if len(waits) != 2 {
		t.Fatalf("waits = %d, want 2", len(waits))
	}
	for _, wait := range waits {
		if wait.EndedAt == nil || !wait.EndedAt.Equal(at) || wait.EndedHow == nil || *wait.EndedHow != "service" {
			t.Fatalf("boundary wait %d = %+v, want ended as service at %v", wait.ID, wait, at)
		}
	}
}

// TestChunkCheckCycleExpansionOverVariableLimit checks checkCycle expands and
// detects a cycle when the changed item list exceeds SQLite's variable limit.
func TestChunkCheckCycleExpansionOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	const count = 33000
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := chunkInsertRows(tx, "items", "id, project_id, kind, title", 4, count, func(i int) []any {
			return []any{int64(i + 1), int64(project), string(KindUnit), fmt.Sprintf("item-%d", i+1)}
		}); err != nil {
			return err
		}
		return tx.Create(&[]dependencyRow{
			{ItemID: 1, DependsOn: count, Until: EventStarted, Blocks: StepStart, Reason: "one waits last"},
			{ItemID: count, DependsOn: 1, Until: EventStarted, Blocks: StepStart, Reason: "last waits one"},
		}).Error
	}); err != nil {
		t.Fatalf("seeding cycle data: %v", err)
	}
	ids := make([]ItemID, count)
	for i := range ids {
		ids[i] = ItemID(i + 1)
	}
	var cycleErr error
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		cycleErr = f.svc.checkCycle(tx, ids, nil)
		return nil
	}); err != nil {
		t.Fatalf("reading for checkCycle: %v", err)
	}
	if cycleErr == nil {
		t.Fatalf("checkCycle over variable limit returned nil, want dependency cycle")
	}
	code, ok := apperr.CodeOf(cycleErr)
	if !ok || code != apperr.DependencyCycle {
		t.Fatalf("checkCycle error = %v, want code %q", cycleErr, apperr.DependencyCycle)
	}
	detail := cycleErr.Error()
	if !strings.Contains(detail, "item 1") || !strings.Contains(detail, fmt.Sprintf("item %d", count)) {
		t.Fatalf("cycle detail %q does not name both cycle items", detail)
	}
}

// TestChunkTracesReadOverVariableLimit checks Traces reads traces, latest
// landings, fixes and lines across chunks above SQLite's variable limit.
func TestChunkTracesReadOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	const count = 33000
	const firstID = 100000
	const landBase = 200000
	at := f.clock.Now()
	ids := make([]ItemID, count)
	for i := range ids {
		ids[i] = ItemID(i + 1)
	}
	landItems := []ItemID{1, 10000, 10001, count}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := chunkInsertRows(tx, "items", "id, project_id, kind, title", 4, count, func(i int) []any {
			return []any{int64(i + 1), int64(project), string(KindUnit), fmt.Sprintf("item-%d", i+1)}
		}); err != nil {
			return err
		}
		if err := chunkInsertRows(tx, "events", "id, item_id, position, at, event", 5, count, func(i int) []any {
			return []any{int64(firstID + i), int64(1), i + 1, at, string(EventSubmitted)}
		}); err != nil {
			return err
		}
		landPositions := []int{count + 1, 1, 1, 1}
		for i, item := range landItems {
			if err := tx.Create(&eventRow{
				ID: EventID(landBase + i), ItemID: item, Position: landPositions[i],
				At: at, Event: EventLanded, Commit: fmt.Sprintf("c%d", i+1),
			}).Error; err != nil {
				return err
			}
		}
		if err := chunkInsertRows(tx, "origin_traces", "event_id, item_id, state, detail", 4, count, func(i int) []any {
			return []any{int64(firstID + i), int64(1), TraceReady, ""}
		}); err != nil {
			return err
		}
		for i, item := range landItems {
			if err := tx.Create(&originTraceRow{
				EventID: EventID(landBase + i), ItemID: item, State: TraceReady,
			}).Error; err != nil {
				return err
			}
		}
		fixes := []originTraceFixRow{
			{EventID: firstID, FixCommit: "bbb", State: TraceFixUntried},
			{EventID: firstID, FixCommit: "aaa", State: TraceFixUntried},
			{EventID: firstID + 9999, FixCommit: "fix1", State: TraceFixUntried},
			{EventID: firstID + 10000, FixCommit: "fix2", State: TraceFixUntried},
			{EventID: firstID + count - 1, FixCommit: "fix3", State: TraceFixUntried},
		}
		for i := range fixes {
			if err := tx.Create(&fixes[i]).Error; err != nil {
				return err
			}
		}
		lines := []originTraceLineRow{
			{EventID: firstID, FixCommit: "aaa", Commit: "z", Lines: 1},
			{EventID: firstID, FixCommit: "aaa", Commit: "a", Lines: 2},
			{EventID: firstID, FixCommit: "aaa", Commit: "self", OriginItemID: chunkItemPtr(1), Lines: 3},
			{EventID: firstID, FixCommit: "bbb", Commit: "m", OriginItemID: chunkItemPtr(2), Lines: 4},
		}
		for i := range lines {
			if err := tx.Create(&lines[i]).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seeding trace data: %v", err)
	}

	got, err := f.svc.Traces(f.db, ids)
	if err != nil {
		t.Fatalf("Traces over variable limit: %v", err)
	}
	traces := got[1]
	if len(traces) != count+1 {
		t.Fatalf("Traces(item 1) = %d, want %d", len(traces), count+1)
	}
	if traces[0].Event != firstID || traces[count-1].Event != firstID+count-1 ||
		traces[count].Event != landBase || !traces[count].Current {
		t.Fatalf("Traces(item 1) boundaries = first %d, last %d, landing %+v",
			traces[0].Event, traces[count-1].Event, traces[count])
	}
	if traces[0].Current || traces[count-1].Current {
		t.Fatalf("Traces(item 1) Current = first %v last %v, want false",
			traces[0].Current, traces[count-1].Current)
	}
	first := traces[0]
	if len(first.Fixes) != 2 || first.Fixes[0].Commit != "aaa" || first.Fixes[1].Commit != "bbb" {
		t.Fatalf("first trace fixes = %+v, want aaa then bbb", first.Fixes)
	}
	wantLines := []TraceLine{
		{Fix: "aaa", Commit: "a", Lines: 2},
		{Fix: "aaa", Commit: "z", Lines: 1},
		{Fix: "bbb", Commit: "m", Unit: 2, Lines: 4},
	}
	if len(first.Lines) != len(wantLines) {
		t.Fatalf("first trace lines = %+v, want %+v", first.Lines, wantLines)
	}
	for i, want := range wantLines {
		if first.Lines[i] != want {
			t.Fatalf("first trace line[%d] = %+v, want %+v", i, first.Lines[i], want)
		}
	}
	for _, item := range []ItemID{10000, 10001, count} {
		list := got[item]
		wantEvent := EventID(landBase + indexOfItem(landItems, item))
		if len(list) != 1 || list[0].Event != wantEvent || !list[0].Current {
			t.Fatalf("Traces(item %d) = %+v, want one current landing trace", item, list)
		}
	}
}

func chunkItemPtr(id int64) *ItemID {
	value := ItemID(id)
	return &value
}

func indexOfItem(items []ItemID, item ItemID) int {
	for i, value := range items {
		if value == item {
			return i
		}
	}
	return -1
}

// TestChunkTraceWorkerPendingFixesOverVariableLimit checks the trace worker
// loads pending fixes across chunks above SQLite's bound-variable limit.
func TestChunkTraceWorkerPendingFixesOverVariableLimit(t *testing.T) {
	t.Parallel()
	env := newTraceWorkerEnv(t)
	const count = 33000
	const firstID = 100000
	issue := env.issue
	item := queryAddItem(t, env.f, itemRow{
		ProjectID: env.project, Kind: KindUnit, Title: "bulk trace", Issue: &issue,
	})
	at := env.f.clock.Now()
	if err := dbtx.Write(t.Context(), env.f.db, func(tx *gorm.DB) error {
		if err := chunkInsertRows(tx, "events", "id, item_id, position, at, event", 5, count, func(i int) []any {
			return []any{int64(firstID + i), int64(item), i + 1, at, string(EventSubmitted)}
		}); err != nil {
			return err
		}
		if err := chunkInsertRows(tx, "origin_traces", "event_id, item_id, state, detail", 4, count, func(i int) []any {
			return []any{int64(firstID + i), int64(item), TracePending, "pending"}
		}); err != nil {
			return err
		}
		if err := chunkInsertRows(tx, "origin_trace_fixes", "event_id, fix_commit, state, detail, timeouts", 5, count, func(i int) []any {
			commit := fmt.Sprintf("f%05d", i+1)
			if i == 0 {
				commit = "b"
			}
			return []any{int64(firstID + i), commit, TraceFixUntried, "", 0}
		}); err != nil {
			return err
		}
		return tx.Create(&originTraceFixRow{
			EventID: firstID, FixCommit: "a", State: TraceFixUntried,
		}).Error
	}); err != nil {
		t.Fatalf("seeding trace worker data: %v", err)
	}

	snapshots, factErrors, err := env.f.svc.traces.loadTraceSnapshots(t.Context())
	if err != nil {
		t.Fatalf("loadTraceSnapshots over variable limit: %v", err)
	}
	if len(factErrors) != 0 {
		t.Fatalf("loadTraceSnapshots fact errors = %+v, want none", factErrors)
	}
	if len(snapshots) != count {
		t.Fatalf("loadTraceSnapshots snapshots = %d, want %d", len(snapshots), count)
	}
	if snapshots[0].EventID != firstID || snapshots[count-1].EventID != firstID+count-1 {
		t.Fatalf("snapshot boundaries = first %d last %d", snapshots[0].EventID, snapshots[count-1].EventID)
	}
	if fixes := snapshots[0].Fixes; len(fixes) != 2 || fixes[0].Commit != "a" || fixes[1].Commit != "b" {
		t.Fatalf("first snapshot fixes = %+v, want a then b", snapshots[0].Fixes)
	}
	for _, i := range []int{10000, 10001, count - 1} {
		if snapshots[i].EventID != firstID+EventID(i) || len(snapshots[i].Fixes) != 1 {
			t.Fatalf("snapshot[%d] = %+v, want event %d with one fix", i, snapshots[i], firstID+i)
		}
	}
}
