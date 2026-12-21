package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

func linkedChange(seq int64, linkID ledger.LinkID, kind, ref string) ledger.Change {
	data, err := json.Marshal(ledger.AgentLinkData{Kind: kind, Ref: ref})
	if err != nil {
		panic(err)
	}
	return ledger.Change{Seq: seq, Kind: ledger.ChangeAgentLinked, Ref: int64(linkID), Data: data}
}

func unlinkedChange(seq int64, linkID ledger.LinkID, kind, ref string) ledger.Change {
	data, err := json.Marshal(ledger.AgentLinkData{Kind: kind, Ref: ref})
	if err != nil {
		panic(err)
	}
	return ledger.Change{Seq: seq, Kind: ledger.ChangeAgentUnlinked, Ref: int64(linkID), Data: data}
}

func unrelatedChange(seq int64, data string) ledger.Change {
	return ledger.Change{Seq: seq, Kind: ledger.ChangeEvent, Data: json.RawMessage(data)}
}

func seedBulkRequests(t testing.TB, handle *gorm.DB, sid session.SessionID, count int, at time.Time, agentID string, tokens Tokens, attributed string, linkID ledger.LinkID) RunID {
	t.Helper()
	at = normalizeTime(at)
	attrsMap := map[string]any{
		"input_tokens":          tokens.Input,
		"output_tokens":         tokens.Output,
		"cache_read_tokens":     tokens.CacheRead,
		"cache_creation_tokens": tokens.CacheCreation,
	}
	if agentID != "" {
		attrsMap["agent_id"] = agentID
	}
	attrsBytes, err := json.Marshal(attrsMap)
	if err != nil {
		t.Fatalf("encode attrs: %v", err)
	}
	attrs := string(attrsBytes)
	var runID RunID
	err = dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
		if createErr := tx.Raw(
			`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at) VALUES (?, ?, ?) RETURNING id`,
			int64(sid), at, at,
		).Scan(&runID).Error; createErr != nil {
			return fmt.Errorf("creating bulk run: %w", createErr)
		}
		for seq := 1; seq <= count; seq++ {
			if insertErr := tx.Exec(
				`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs, agent_id, workflow_run_id, attributed, link_id)
				 VALUES (?, ?, 'api_request', ?, ?, ?, ?, ?, '', ?, ?)`,
				int64(runID), int64(sid), int64(seq), at, at, attrs, agentID, attributed, int64(linkID),
			).Error; insertErr != nil {
				return fmt.Errorf("inserting bulk event: %w", insertErr)
			}
		}
		day := localDay(at)
		for _, token := range tokenTypeValues(tokens) {
			if splitErr := tx.Exec(
				`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
				int64(sid), day, attributed, token.name, token.value*int64(count), int64(count),
			).Error; splitErr != nil {
				return fmt.Errorf("inserting bulk split: %w", splitErr)
			}
			if attributed == link && linkID != 0 {
				if linkErr := tx.Exec(
					`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
					int64(linkID), int64(sid), day, token.name, token.value*int64(count), int64(count),
				).Error; linkErr != nil {
					return fmt.Errorf("inserting bulk link tokens: %w", linkErr)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed bulk requests: %v", err)
	}
	return runID
}

func readStateRow(t testing.TB, handle *gorm.DB) (stateRow, bool) {
	t.Helper()
	var row stateRow
	var found bool
	err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
		var loadErr error
		row, found, loadErr = loadState(tx)
		return loadErr
	})
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	return row, found
}

func requireLedgerSeq(t testing.TB, handle *gorm.DB, want int64) {
	t.Helper()
	row, found := readStateRow(t, handle)
	if !found || row.LedgerSeq == nil {
		t.Fatalf("ledger_seq = nil (found %v), want %d", found, want)
	}
	if *row.LedgerSeq != want {
		t.Fatalf("ledger_seq = %d, want %d", *row.LedgerSeq, want)
	}
}

func requireNoLedgerSeq(t testing.TB, handle *gorm.DB) {
	t.Helper()
	row, found := readStateRow(t, handle)
	if found && row.LedgerSeq != nil {
		t.Fatalf("ledger_seq = %d, want unset", *row.LedgerSeq)
	}
}

func countAttributedEvents(t testing.TB, handle *gorm.DB, attributed string, linkID ledger.LinkID) int64 {
	t.Helper()
	var count int64
	if err := handle.Table("telemetry_events").
		Where("attributed = ? AND link_id = ?", attributed, int64(linkID)).
		Count(&count).Error; err != nil {
		t.Fatalf("count attributed events: %v", err)
	}
	return count
}

func eventBySequence(t testing.TB, handle *gorm.DB, sequence int64) eventRow {
	t.Helper()
	for _, event := range readEvents(t, handle) {
		if event.Sequence == sequence {
			return event
		}
	}
	t.Fatalf("event sequence %d not found", sequence)
	return eventRow{}
}

func (e *writerEnv) enqueueEventRecord(key string, sid session.SessionID, ev Event) {
	e.t.Helper()
	e.r.mu.Lock()
	added := e.r.state.enqueueLocked(eventQueuedRecord(key, sid, e.clk.Now(), ev))
	e.r.mu.Unlock()
	if !added {
		e.t.Fatalf("enqueue rejected %q", key)
	}
}

func (e *writerEnv) enqueueAPIRequest(key string, sid session.SessionID, sequence int64, at time.Time, attrs map[string]AttributeValue) {
	e.t.Helper()
	e.lookup.set(key, sid)
	ev := mustWhitelistEvent(e.t, LogRecord{Name: "api_request", Sequence: sequence, At: at, Attrs: attrs})
	e.enqueueEventRecord(key, sid, ev)
}

func (e *writerEnv) enqueueUserPrompt(key string, sid session.SessionID, sequence int64, at time.Time) {
	e.t.Helper()
	e.lookup.set(key, sid)
	ev := mustWhitelistEvent(e.t, LogRecord{
		Name:     "user_prompt",
		Sequence: sequence,
		At:       at,
		Attrs:    map[string]AttributeValue{"prompt_length": IntValue(1)},
	})
	e.enqueueEventRecord(key, sid, ev)
}

// TestRecomputeInitialSyncLoadsActiveLinks checks that startup loads active links and excludes removed ones before writing requests.
func TestRecomputeInitialSyncLoadsActiveLinks(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.ledger.setLinks([]ledger.AgentLink{
		{ID: 7, Kind: ledger.LinkWorkflow, Ref: "wf_live"},
		{ID: 8, Kind: ledger.LinkAgent, Ref: "a_removed", RemovedAt: base.Add(-time.Hour)},
	})
	env.start()
	env.waitForTimer(writerInterval)
	filters := env.ledger.agentLinkFilterSnapshot()
	if len(filters) == 0 {
		t.Fatal("AgentLinks was not called during startup sync")
	}
	for i, filter := range filters {
		if !filter.Active {
			t.Errorf("AgentLinks filter %d = %+v, want Active true", i, filter)
		}
	}

	at := base.Add(-time.Minute)
	env.enqueueAPIRequest("key-live", 1, 1, at, attributionRequestAttrs("ok", "", "", "wf_live", Tokens{Input: 10}))
	env.enqueueAPIRequest("key-removed", 1, 2, at, attributionRequestAttrs("ok", "a_removed", "", "", Tokens{Input: 20}))
	env.clk.Advance(writerInterval)
	if obs := env.store.next(t); obs.err != nil {
		t.Fatalf("write batch error: %v", obs.err)
	}
	env.waitForTimer(batchGap)

	if got := eventBySequence(t, env.db, 1); got.Attributed != link || got.LinkID != 7 {
		t.Errorf("workflow request attribution = (%q, %d), want (link, 7)", got.Attributed, got.LinkID)
	}
	if got := eventBySequence(t, env.db, 2); got.Attributed != unattributed || got.LinkID != 0 {
		t.Errorf("removed agent request attribution = (%q, %d), want (unattributed, 0)", got.Attributed, got.LinkID)
	}
	env.stop()
}

// TestRecomputeReplaysChangesFromZeroAcrossPages checks replay from zero, page size, and ignoring unrelated change payloads.
func TestRecomputeReplaysChangesFromZeroAcrossPages(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	t.Run("pages to the end and saves last non-link sequence", func(t *testing.T) {
		env := newWriterEnv(t, base, DefaultRetention)
		changes := make([]ledger.Change, 0, 1205)
		for seq := int64(1); seq <= 1205; seq++ {
			changes = append(changes, unrelatedChange(seq, "not json"))
		}
		env.ledger.setChanges(changes)
		env.start()
		env.waitForTimer(batchGap)
		calls := env.ledger.changeCallSnapshot()
		want := []fakeChangeCall{{After: 0, Limit: 500}, {After: 500, Limit: 500}, {After: 1000, Limit: 500}}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("Changes calls = %+v, want %+v", calls, want)
		}
		requireLedgerSeq(t, env.db, 1205)
		env.stop()
	})

	t.Run("decodes only link changes", func(t *testing.T) {
		env := newWriterEnv(t, base, DefaultRetention)
		tokens := Tokens{Input: 11, Output: 22, CacheRead: 33, CacheCreation: 44}
		at := base.Add(-time.Minute)
		mustStoreBatch(t, env.db, Batch{Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, at, "api_request", 1, at, attributionRequestAttrs("ok", "a1", "", "", tokens)),
		}}, nil)
		env.ledger.setChanges([]ledger.Change{
			unrelatedChange(1, "not json"),
			linkedChange(2, 7, ledger.LinkAgent, "a1"),
			unrelatedChange(3, "{"),
		})
		env.start()
		env.waitForTimer(batchGap)
		event := eventBySequence(t, env.db, 1)
		if event.Attributed != link || event.LinkID != 7 {
			t.Fatalf("event attribution = (%q, %d), want (link, 7)", event.Attributed, event.LinkID)
		}
		requireLedgerSeq(t, env.db, 3)
		day := localDay(at)
		requireLinkTokenRows(t, env.db, linkTokenRowsFor(7, 1, day, 1, tokens))
		env.stop()
	})
}

// TestRecomputeStartsAfterSavedLedgerSeq checks that replay begins after the persisted sequence.
func TestRecomputeStartsAfterSavedLedgerSeq(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	at := base.Add(-time.Minute)
	mustStoreBatch(t, env.db, Batch{Events: []BatchEvent{
		makeBatchEvent(t, "key-1", 1, at, "api_request", 1, at, attributionRequestAttrs("ok", "a1", "", "", Tokens{Input: 10})),
	}}, nil)
	if err := dbtx.Write(context.Background(), env.db, func(tx *gorm.DB) error {
		return saveLedgerSeq(tx, 5)
	}); err != nil {
		t.Fatalf("saveLedgerSeq: %v", err)
	}
	env.ledger.setChanges([]ledger.Change{
		linkedChange(1, 7, ledger.LinkAgent, "a1"),
		linkedChange(6, 8, ledger.LinkAgent, "a1"),
	})
	env.start()
	env.waitForTimer(batchGap)
	calls := env.ledger.changeCallSnapshot()
	if len(calls) != 1 || calls[0].After != 5 || calls[0].Limit != ledgerChangesPageSize {
		t.Fatalf("Changes calls = %+v, want one call after 5 with limit %d", calls, ledgerChangesPageSize)
	}
	if event := eventBySequence(t, env.db, 1); event.Attributed != link || event.LinkID != 8 {
		t.Fatalf("event attribution = (%q, %d), want (link, 8)", event.Attributed, event.LinkID)
	}
	requireLedgerSeq(t, env.db, 6)
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(8, 1, localDay(at), 1, Tokens{Input: 10}))
	env.stop()
}

// TestRecomputeLinkUnlinkAndRelink checks request recomputation after link, unlink, and relink to a new link ID.
func TestRecomputeLinkUnlinkAndRelink(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	at := base.Add(-time.Minute)
	tokens := Tokens{Input: 10, Output: 2}
	mustStoreBatch(t, env.db, Batch{Events: []BatchEvent{
		makeBatchEvent(t, "key-1", 1, at, "api_request", 1, at, attributionRequestAttrs("ok", "a1", "", "", tokens)),
	}}, nil)
	env.ledger.setChanges([]ledger.Change{
		linkedChange(1, 7, ledger.LinkAgent, "a1"),
		unlinkedChange(2, 7, ledger.LinkAgent, "a1"),
		linkedChange(3, 8, ledger.LinkAgent, "a1"),
	})
	day := localDay(at)
	env.start()

	env.waitForTimer(batchGap)
	if event := eventBySequence(t, env.db, 1); event.Attributed != link || event.LinkID != 7 {
		t.Fatalf("after link: attribution = (%q, %d), want (link, 7)", event.Attributed, event.LinkID)
	}
	requireLedgerSeq(t, env.db, 1)
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(7, 1, day, 1, tokens))

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	if event := eventBySequence(t, env.db, 1); event.Attributed != unattributed || event.LinkID != 0 {
		t.Fatalf("after unlink: attribution = (%q, %d), want (unattributed, 0)", event.Attributed, event.LinkID)
	}
	requireLedgerSeq(t, env.db, 2)
	requireLinkTokenRows(t, env.db, nil)
	requireDailySplitRows(t, env.db, dailySplitRowsFor(1, day, unattributed, 1, tokens))

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	if event := eventBySequence(t, env.db, 1); event.Attributed != link || event.LinkID != 8 {
		t.Fatalf("after relink: attribution = (%q, %d), want (link, 8)", event.Attributed, event.LinkID)
	}
	requireLedgerSeq(t, env.db, 3)
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(8, 1, day, 1, tokens))
	requireDailySplitRows(t, env.db, dailySplitRowsFor(1, day, link, 1, tokens))
	env.stop()
}

// TestRecomputeUnlinkFallsBackToParentLink checks that removing a child link recomputes requests to the parent link.
func TestRecomputeUnlinkFallsBackToParentLink(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	at := base.Add(-time.Minute)
	parentTokens := Tokens{Input: 10}
	childTokens := Tokens{Input: 20}
	parentLink := linkTable{{kind: ledger.LinkAgent, ref: "a_parent"}: 10}
	mustStoreBatch(t, env.db, Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "key-1", 1, at, "api_request", 1, at, attributionRequestAttrs("ok", "a_parent", "", "", parentTokens)),
			makeBatchEvent(t, "key-1", 1, at, "api_request", 2, at, attributionRequestAttrs("ok", "a_child", "a_parent", "", childTokens)),
		},
		Links: parentLink,
	}, nil)
	env.ledger.setLinks([]ledger.AgentLink{{ID: 10, Kind: ledger.LinkAgent, Ref: "a_parent"}})
	env.ledger.setChanges([]ledger.Change{
		linkedChange(1, 8, ledger.LinkAgent, "a_child"),
		unlinkedChange(2, 8, ledger.LinkAgent, "a_child"),
	})

	env.start()
	env.waitForTimer(batchGap)
	if event := eventBySequence(t, env.db, 2); event.Attributed != link || event.LinkID != 8 {
		t.Fatalf("after child link: attribution = (%q, %d), want (link, 8)", event.Attributed, event.LinkID)
	}
	requireLedgerSeq(t, env.db, 1)

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	if event := eventBySequence(t, env.db, 2); event.Attributed != link || event.LinkID != 10 {
		t.Fatalf("after child unlink: attribution = (%q, %d), want (link, 10)", event.Attributed, event.LinkID)
	}
	requireLedgerSeq(t, env.db, 2)
	day := localDay(at)
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(10, 1, day, 2, Tokens{Input: 30}))
	env.stop()
}

func seedDescendantGraph(t *testing.T, env *writerEnv, base time.Time) {
	t.Helper()
	at := base.Add(-time.Minute)
	events := []BatchEvent{
		makeBatchEvent(t, "run-1", 1, base, "api_request", 1, at, attributionRequestAttrs("ok", "a_root", "", "wf_1", Tokens{Input: 100})),
		makeBatchEvent(t, "run-1", 1, base, "api_request", 2, at, attributionRequestAttrs("ok", "a_mid", "a_root", "", Tokens{Input: 200})),
		makeBatchEvent(t, "run-1", 1, base, "api_request", 3, at, attributionRequestAttrs("ok", "a_leaf", "a_mid", "", Tokens{Input: 300})),
		makeBatchEvent(t, "run-1", 1, base, "api_request", 4, at, attributionRequestAttrs("ok", "a_other", "", "", Tokens{Input: 400})),
		makeBatchEvent(t, "run-2", 2, base, "api_request", 10, at, attributionRequestAttrs("ok", "a_root2", "", "wf_2", Tokens{Input: 500})),
		makeBatchEvent(t, "run-2", 2, base, "api_request", 11, at, attributionRequestAttrs("ok", "a_child2", "a_root2", "", Tokens{Input: 600})),
		makeBatchEvent(t, "run-1", 1, base, "api_request", 5, at, attributionRequestAttrs("ok", "", "", "wf_1", Tokens{Input: 70})),
	}
	mustStoreBatch(t, env.db, Batch{Events: events}, nil)
}

// TestRecomputeDescendantAgentLink checks that an agent link recomputes its multi-level descendants in the same run only.
func TestRecomputeDescendantAgentLink(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	seedDescendantGraph(t, env, base)
	env.ledger.setChanges([]ledger.Change{linkedChange(1, 8, ledger.LinkAgent, "a_root")})
	env.start()
	env.waitForTimer(batchGap)

	for _, sequence := range []int64{1, 2, 3} {
		if event := eventBySequence(t, env.db, sequence); event.Attributed != link || event.LinkID != 8 {
			t.Errorf("event %d attribution = (%q, %d), want (link, 8)", sequence, event.Attributed, event.LinkID)
		}
	}
	for _, sequence := range []int64{4, 5, 10, 11} {
		if event := eventBySequence(t, env.db, sequence); event.Attributed == link {
			t.Errorf("event %d attribution = (%q, %d), want not linked to 8", sequence, event.Attributed, event.LinkID)
		}
	}
	if event := eventBySequence(t, env.db, 5); event.Attributed != overhead {
		t.Errorf("main request attribution = (%q, %d), want overhead", event.Attributed, event.LinkID)
	}
	day := localDay(base.Add(-time.Minute))
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(8, 1, day, 3, Tokens{Input: 600}))
	wantSplit := dailySplitRowsFor(1, day, link, 3, Tokens{Input: 600})
	wantSplit = append(wantSplit, dailySplitRowsFor(1, day, unattributed, 1, Tokens{Input: 400})...)
	wantSplit = append(wantSplit, dailySplitRowsFor(1, day, overhead, 1, Tokens{Input: 70})...)
	wantSplit = append(wantSplit, dailySplitRowsFor(2, day, unattributed, 2, Tokens{Input: 1100})...)
	requireDailySplitRows(t, env.db, wantSplit)
	env.stop()
}

// TestRecomputeWorkflowLinkDescendants checks that a workflow link recomputes events in the workflow and its agents' descendants.
func TestRecomputeWorkflowLinkDescendants(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	seedDescendantGraph(t, env, base)
	env.ledger.setChanges([]ledger.Change{linkedChange(1, 9, ledger.LinkWorkflow, "wf_1")})
	env.start()
	env.waitForTimer(batchGap)

	for _, sequence := range []int64{1, 2, 3, 5} {
		if event := eventBySequence(t, env.db, sequence); event.Attributed != link || event.LinkID != 9 {
			t.Errorf("event %d attribution = (%q, %d), want (link, 9)", sequence, event.Attributed, event.LinkID)
		}
	}
	for _, sequence := range []int64{4, 10, 11} {
		if event := eventBySequence(t, env.db, sequence); event.Attributed == link {
			t.Errorf("event %d attribution = (%q, %d), want not linked to 9", sequence, event.Attributed, event.LinkID)
		}
	}
	day := localDay(base.Add(-time.Minute))
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(9, 1, day, 4, Tokens{Input: 670}))
	wantSplit := dailySplitRowsFor(1, day, link, 4, Tokens{Input: 670})
	wantSplit = append(wantSplit, dailySplitRowsFor(1, day, unattributed, 1, Tokens{Input: 400})...)
	wantSplit = append(wantSplit, dailySplitRowsFor(2, day, unattributed, 2, Tokens{Input: 1100})...)
	requireDailySplitRows(t, env.db, wantSplit)

	var usage map[session.SessionID]Usage
	err := dbtx.Read(context.Background(), env.db, func(tx *gorm.DB) error {
		var readErr error
		usage, readErr = newService().SessionUsage(tx, []session.SessionID{1}, Day(day), Day(day))
		return readErr
	})
	if err != nil {
		t.Fatalf("SessionUsage: %v", err)
	}
	if got := usage[1]; got.Overhead != (Tokens{}) || got.Attributed != (Tokens{Input: 670}) ||
		got.Unattributed != (Tokens{Input: 400}) || got.Requests != 5 {
		t.Errorf("SessionUsage = %+v, want overhead cleared, attributed 670, unattributed 400, requests 5", got)
	}
	env.stop()
}

// TestRecomputeIgnoresDeletedRequestsAcrossRetention checks that recomputation changes only retained requests and keeps old totals.
func TestRecomputeIgnoresDeletedRequestsAcrossRetention(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local)
	oldAt := base.AddDate(0, 0, -100)
	recentAt := base.Add(-time.Hour)
	retention := 30 * 24 * time.Hour
	oldTokens := Tokens{Input: 100, Output: 20, CacheRead: 30, CacheCreation: 40}
	recentTokens := Tokens{Input: 5, Output: 6, CacheRead: 7, CacheCreation: 8}
	oldDay := localDay(oldAt)
	recentDay := localDay(recentAt)

	handle := openTelemetryTestDB(t)
	links := linkTable{{kind: ledger.LinkAgent, ref: "a1"}: 7}
	mustStoreBatch(t, handle, Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "hist", 1, base, "api_request", 1, oldAt, attributionRequestAttrs("ok", "a1", "", "", oldTokens)),
			makeBatchEvent(t, "hist", 1, base, "api_request", 2, recentAt, attributionRequestAttrs("ok", "a1", "", "", recentTokens)),
			makeBatchEvent(t, "gone", 2, oldAt, "api_request", 1, oldAt, attributionRequestAttrs("ok", "a2", "", "", Tokens{Input: 999})),
		},
		Links: links,
	}, nil)

	round, err := StartCleanupRound(base, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	driveCleanup(t, handle, round, base)
	if events := readEvents(t, handle); len(events) != 1 || events[0].Sequence != 2 {
		t.Fatalf("events after cleanup = %+v, want only recent request", events)
	}

	env := newWriterEnvWithDB(t, base, retention, handle, false)
	env.ledger.setChanges([]ledger.Change{
		unlinkedChange(1, 7, ledger.LinkAgent, "a1"),
		linkedChange(2, 11, ledger.LinkAgent, "a2"),
	})
	env.start()
	env.waitForTimer(batchGap)
	requireLedgerSeq(t, env.db, 1)
	if event := eventBySequence(t, env.db, 2); event.Attributed != unattributed || event.LinkID != 0 {
		t.Fatalf("recent event attribution = (%q, %d), want (unattributed, 0)", event.Attributed, event.LinkID)
	}
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(7, 1, oldDay, 1, oldTokens))
	requireDailySplitRows(t, env.db, append(
		dailySplitRowsFor(1, oldDay, link, 1, oldTokens),
		append(dailySplitRowsFor(1, recentDay, unattributed, 1, recentTokens),
			dailySplitRowsFor(2, oldDay, unattributed, 1, Tokens{Input: 999})...)...,
	))

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	requireLedgerSeq(t, env.db, 2)
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(7, 1, oldDay, 1, oldTokens))

	var linkTokens map[ledger.LinkID]Tokens
	var usage map[session.SessionID]Usage
	err = dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
		svc := newService()
		var readErr error
		linkTokens, readErr = svc.LinkTokens(tx, []ledger.LinkID{7, 11})
		if readErr != nil {
			return readErr
		}
		usage, readErr = svc.SessionUsage(tx, []session.SessionID{1}, Day(oldDay), Day(recentDay))
		return readErr
	})
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	if linkTokens[7] != oldTokens || linkTokens[11] != (Tokens{}) {
		t.Errorf("LinkTokens = %+v, want 7=%+v and 11 zero", linkTokens, oldTokens)
	}
	if got := usage[1]; got.Attributed != oldTokens || got.Unattributed != recentTokens || got.Requests != 2 {
		t.Errorf("SessionUsage = %+v, want attributed %+v, unattributed %+v, requests 2", got, oldTokens, recentTokens)
	}
	env.stop()
}

// TestRecomputeBatchesRequestsAndWaitsGap checks the 1000-request transaction limit, gap between transactions, and delayed ledger_seq.
func TestRecomputeBatchesRequestsAndWaitsGap(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	at := base.Add(-time.Minute)
	const total = 1001
	seedBulkRequests(t, env.db, 1, total, at, "a1", Tokens{Input: 10}, unattributed, 0)
	env.ledger.setChanges([]ledger.Change{linkedChange(1, 7, ledger.LinkAgent, "a1")})
	env.start()

	env.waitForTimer(batchGap)
	if got := countAttributedEvents(t, env.db, link, 7); got != 1000 {
		t.Fatalf("events linked after first transaction = %d, want 1000", got)
	}
	requireNoLedgerSeq(t, env.db)
	if env.w.Idle() {
		t.Fatal("writer reported idle while recompute batches remained")
	}

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	if got := countAttributedEvents(t, env.db, link, 7); got != total {
		t.Fatalf("events linked after second transaction = %d, want %d", got, total)
	}
	requireLedgerSeq(t, env.db, 1)
	day := localDay(at)
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(7, 1, day, total, Tokens{Input: int64(total) * 10}))
	env.stop()
}

// TestRecomputeRestartAfterStopMatchesUninterrupted checks that stopping midway and restarting replays safely without double counting.
func TestRecomputeRestartAfterStopMatchesUninterrupted(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	handle := openTelemetryTestDB(t)
	at := base.Add(-time.Minute)
	const total = 1001
	seedBulkRequests(t, handle, 1, total, at, "a1", Tokens{Input: 10}, unattributed, 0)
	changes := []ledger.Change{linkedChange(1, 7, ledger.LinkAgent, "a1")}

	first := newWriterEnvWithDB(t, base, DefaultRetention, handle, true)
	first.ledger.setChanges(changes)
	first.start()
	first.waitForTimer(batchGap)
	if got := countAttributedEvents(t, handle, link, 7); got != 1000 {
		t.Fatalf("events linked after first batch = %d, want 1000", got)
	}
	requireNoLedgerSeq(t, handle)
	first.stop()
	if got := countAttributedEvents(t, handle, link, 7); got != 1000 {
		t.Fatalf("events linked after stop = %d, want 1000", got)
	}

	second := newWriterEnvWithDB(t, base, DefaultRetention, handle, false)
	second.ledger.setChanges(changes)
	second.start()
	second.waitForTimer(batchGap)
	if got := countAttributedEvents(t, handle, link, 7); got != 1000 {
		t.Fatalf("events linked after replay scan = %d, want 1000", got)
	}
	requireNoLedgerSeq(t, handle)
	second.clk.Advance(batchGap)
	second.waitForTimer(batchGap)
	if got := countAttributedEvents(t, handle, link, 7); got != total {
		t.Fatalf("events linked after restart = %d, want %d", got, total)
	}
	requireLedgerSeq(t, handle, 1)
	day := localDay(at)
	requireLinkTokenRows(t, handle, linkTokenRowsFor(7, 1, day, total, Tokens{Input: int64(total) * 10}))
	requireDailySplitRows(t, handle, dailySplitRowsFor(1, day, link, total, Tokens{Input: int64(total) * 10}))
	second.stop()
}

// TestRecomputeFailureKeepsLedgerSeqAndRetries checks that a failed recompute transaction leaves ledger_seq unchanged and retries.
func TestRecomputeFailureKeepsLedgerSeqAndRetries(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	handle, fault := openTelemetryTestDBWithFault(t)
	at := base.Add(-time.Minute)
	const total = 1001
	seedBulkRequests(t, handle, 1, total, at, "a1", Tokens{Input: 10}, unattributed, 0)
	env := newWriterEnvWithDB(t, base, DefaultRetention, handle, true)
	env.ledger.setChanges([]ledger.Change{linkedChange(1, 7, ledger.LinkAgent, "a1")})
	env.start()
	env.waitForTimer(batchGap)
	if got := countAttributedEvents(t, handle, link, 7); got != 1000 {
		t.Fatalf("events linked after first batch = %d, want 1000", got)
	}
	requireNoLedgerSeq(t, handle)

	fault.Arm(1)
	env.clk.Advance(batchGap)
	env.waitForTimer(writerInterval)
	if !fault.Fired() {
		t.Fatal("injected recompute write failure did not fire")
	}
	if got := countAttributedEvents(t, handle, link, 7); got != 1000 {
		t.Fatalf("events linked after failed batch = %d, want 1000", got)
	}
	requireNoLedgerSeq(t, handle)
	if logs := env.logBuffer.String(); !strings.Contains(logs, "telemetry attribution recompute failed") {
		t.Errorf("logs missing recompute failure warning: %s", logs)
	}

	env.clk.Advance(writerInterval)
	env.waitForTimer(batchGap)
	if got := countAttributedEvents(t, handle, link, 7); got != total {
		t.Fatalf("events linked after retry = %d, want %d", got, total)
	}
	requireLedgerSeq(t, handle, 1)
	env.stop()
}

// TestRecomputeMalformedChangesLeaveStateUnchanged checks that invalid link change data changes nothing.
func TestRecomputeMalformedChangesLeaveStateUnchanged(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.ledger.setLinks([]ledger.AgentLink{{ID: 7, Kind: ledger.LinkAgent, Ref: "a_keep"}})
	at := base.Add(-time.Minute)
	mustStoreBatch(t, env.db, Batch{Events: []BatchEvent{
		makeBatchEvent(t, "key-1", 1, at, "api_request", 1, at, attributionRequestAttrs("ok", "a_bad", "", "", Tokens{Input: 10})),
	}}, nil)
	env.ledger.setChanges([]ledger.Change{
		linkedChange(1, 9, ledger.LinkAgent, "a_bad"),
		{Seq: 2, Kind: ledger.ChangeAgentUnlinked, Ref: 7, Data: json.RawMessage("not json")},
	})

	wrote, proceed := env.w.syncLedgerChanges(context.Background())
	if wrote || proceed {
		t.Fatalf("syncLedgerChanges = (wrote %v, proceed %v), want false, false", wrote, proceed)
	}
	if env.w.ledgerSeq != 0 {
		t.Errorf("writer ledgerSeq = %d, want 0", env.w.ledgerSeq)
	}
	wantLinks := linkTable{{kind: ledger.LinkAgent, ref: "a_keep"}: 7}
	if !reflect.DeepEqual(env.w.links, wantLinks) {
		t.Errorf("writer links = %v, want %v", env.w.links, wantLinks)
	}
	requireNoLedgerSeq(t, env.db)
	if rows := readLinkTokenRows(t, env.db); len(rows) != 0 {
		t.Errorf("link token rows = %+v, want none", rows)
	}
	if event := eventBySequence(t, env.db, 1); event.Attributed != unattributed {
		t.Errorf("event attribution = %q, want unattributed", event.Attributed)
	}
}

// TestRecomputeMalformedChangeBlocksRoundAndRetries checks that a malformed change waits a round before retrying.
func TestRecomputeMalformedChangeBlocksRoundAndRetries(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	env := newWriterEnv(t, base, DefaultRetention)
	env.ledger.setChanges([]ledger.Change{{Seq: 1, Kind: ledger.ChangeAgentLinked, Ref: 7, Data: json.RawMessage("{")}})
	env.enqueueUserPrompt("key-bad", 1, 1, base.Add(-time.Minute))
	env.start()
	env.waitForTimer(writerInterval)
	if events := readEvents(t, env.db); len(events) != 0 {
		t.Fatalf("events after malformed change = %+v, want none", events)
	}
	requireNoLedgerSeq(t, env.db)
	if env.w.Idle() {
		t.Fatal("writer reported idle while malformed change awaited retry")
	}
	if logs := env.logBuffer.String(); !strings.Contains(logs, "telemetry ledger changes invalid") {
		t.Errorf("logs missing invalid change warning: %s", logs)
	}
	env.stop()
}

// TestWriterLedgerFailureRetriesAndAllowsLaterBatches checks initial link load retry and that later change-read failures do not block batches.
func TestWriterLedgerFailureRetriesAndAllowsLaterBatches(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	at := base.Add(-time.Minute)

	t.Run("initial AgentLinks failure retries without writing a batch", func(t *testing.T) {
		env := newWriterEnv(t, base, DefaultRetention)
		env.ledger.failNextAgentLinks(errors.New("links unavailable"))
		env.enqueueUserPrompt("key-initial", 1, 1, at)
		env.start()
		env.waitForTimer(writerInterval)
		if events := readEvents(t, env.db); len(events) != 0 {
			t.Fatalf("events after initial sync failure = %+v, want none", events)
		}
		if env.w.Idle() {
			t.Fatal("writer reported idle before initial link sync succeeded")
		}
		if logs := env.logBuffer.String(); !strings.Contains(logs, "telemetry ledger links read failed") {
			t.Errorf("logs missing initial sync warning: %s", logs)
		}
		env.clk.Advance(writerInterval)
		if obs := env.store.next(t); obs.err != nil || len(obs.batch.Events) != 1 {
			t.Fatalf("batch after retry = %+v, err %v", obs.batch, obs.err)
		}
		env.waitForTimer(batchGap)
		if events := readEvents(t, env.db); len(events) != 1 {
			t.Fatalf("events after retry = %+v, want 1", events)
		}
		filters := env.ledger.agentLinkFilterSnapshot()
		if len(filters) < 2 || !filters[0].Active || !filters[1].Active {
			t.Errorf("AgentLinks filters = %+v, want at least two Active calls", filters)
		}
		env.stop()
	})

	t.Run("later Changes failure still writes the batch", func(t *testing.T) {
		env := newWriterEnv(t, base, DefaultRetention)
		tokens := Tokens{Input: 10, Output: 2}
		env.ledger.setLinks([]ledger.AgentLink{{ID: 7, Kind: ledger.LinkAgent, Ref: "a1"}})
		env.ledger.setChanges([]ledger.Change{linkedChange(1, 8, ledger.LinkAgent, "a1")})
		env.ledger.failNextChanges(errors.New("changes unavailable"))
		env.enqueueAPIRequest("key-later", 2, 1, at, attributionRequestAttrs("ok", "a1", "", "", tokens))
		env.start()
		if obs := env.store.next(t); obs.err != nil || len(obs.batch.Events) != 1 {
			t.Fatalf("batch after changes failure = %+v, err %v", obs.batch, obs.err)
		}
		env.waitForTimer(batchGap)
		if event := eventBySequence(t, env.db, 1); event.Attributed != link || event.LinkID != 7 {
			t.Fatalf("event during changes failure = (%q, %d), want (link, 7)", event.Attributed, event.LinkID)
		}
		day := localDay(at)
		requireLinkTokenRows(t, env.db, linkTokenRowsFor(7, 2, day, 1, tokens))
		requireDailySplitRows(t, env.db, dailySplitRowsFor(2, day, link, 1, tokens))
		requireNoLedgerSeq(t, env.db)
		if logs := env.logBuffer.String(); !strings.Contains(logs, "telemetry ledger changes read failed") {
			t.Errorf("logs missing changes read warning: %s", logs)
		}

		env.clk.Advance(writerInterval)
		env.waitForTimer(batchGap)
		if event := eventBySequence(t, env.db, 1); event.Attributed != link || event.LinkID != 8 {
			t.Fatalf("event after retry = (%q, %d), want (link, 8)", event.Attributed, event.LinkID)
		}
		requireLedgerSeq(t, env.db, 1)
		requireLinkTokenRows(t, env.db, linkTokenRowsFor(8, 2, day, 1, tokens))
		requireDailySplitRows(t, env.db, dailySplitRowsFor(2, day, link, 1, tokens))
		env.stop()
	})
}

// TestWriterWriteFailureCountsAndKeepsLedgerState checks that a telemetry write failure is counted and preserves ledger state.
func TestWriterWriteFailureCountsAndKeepsLedgerState(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	handle, fault := openTelemetryTestDBWithFault(t)
	cleanedUntil := normalizeTime(base.Add(-time.Hour))
	if err := handle.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until, ledger_seq) VALUES (?, ?, ?, ?)`,
		normalizeTime(base), int64(DefaultRetention/time.Second), cleanedUntil, 5,
	).Error; err != nil {
		t.Fatalf("seed state: %v", err)
	}
	env := newWriterEnvWithDB(t, base, DefaultRetention, handle, false)
	env.enqueueUserPrompt("key-fail", 1, 1, base.Add(-time.Minute))
	fault.Arm(1)
	env.start()
	env.waitForTimer(batchGap)
	if !fault.Fired() {
		t.Fatal("injected telemetry write failure did not fire")
	}
	if events := readEvents(t, handle); len(events) != 0 {
		t.Fatalf("events after failed write = %+v, want none", events)
	}
	row, found := readStateRow(t, handle)
	if !found || row.LedgerSeq == nil || *row.LedgerSeq != 5 || row.CleanedUntil == nil || !row.CleanedUntil.Equal(cleanedUntil) {
		t.Fatalf("state after failed write = %+v (found %v), want ledger_seq 5 and cleaned_until %v", row, found, cleanedUntil)
	}

	fault.Arm(0)
	env.clk.Advance(batchGap)
	env.waitForTimer(writerInterval)
	env.clk.Advance(writerInterval)
	env.waitForTimer(batchGap)
	if got := dropsByReason(t, handle)[dropWriteFailed]; got != 1 {
		t.Fatalf("write-failed drops = %d, want 1", got)
	}
	row, found = readStateRow(t, handle)
	if !found || row.LedgerSeq == nil || *row.LedgerSeq != 5 || row.CleanedUntil == nil || !row.CleanedUntil.Equal(cleanedUntil) {
		t.Fatalf("state after drop write = %+v (found %v), want ledger_seq 5 and cleaned_until %v", row, found, cleanedUntil)
	}
	env.stop()
}

type seededPlanEvent struct {
	id            int64
	name          string
	runID         RunID
	agentID       string
	workflowRunID string
	attributed    string
	linkID        ledger.LinkID
}

func seedRecomputePlanData(t *testing.T, handle *gorm.DB, base time.Time) (agentExpected, workflowExpected map[int64]bool) {
	t.Helper()
	const (
		runCount       = 4
		eventsPerRun   = 200
		eventBatchSize = 50
		otherAgents    = 24
	)
	at := base.Add(-time.Minute)
	rootAgentID := "agent-root-0"
	rootWorkflowID := "wf-root-0"
	treeAgents := map[string]bool{
		rootAgentID:     true,
		"agent-child-0": true,
		"agent-leaf-0":  true,
	}
	agentExpected = make(map[int64]bool)
	workflowExpected = make(map[int64]bool)
	events := make([]seededPlanEvent, 0, runCount*eventsPerRun)
	var nextID int64 = 1

	err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
		for runIndex := 0; runIndex < runCount; runIndex++ {
			sid := session.SessionID(runIndex + 1)
			var runID RunID
			if err := tx.Raw(
				`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at) VALUES (?, ?, ?) RETURNING id`,
				int64(sid), at, at,
			).Scan(&runID).Error; err != nil {
				return fmt.Errorf("inserting plan run: %w", err)
			}
			root := fmt.Sprintf("agent-root-%d", runIndex)
			child := fmt.Sprintf("agent-child-%d", runIndex)
			leaf := fmt.Sprintf("agent-leaf-%d", runIndex)
			workflow := fmt.Sprintf("wf-root-%d", runIndex)
			agents := [][4]any{
				{int64(runID), root, "", workflow},
				{int64(runID), child, root, ""},
				{int64(runID), leaf, child, ""},
			}
			for other := 0; other < otherAgents; other++ {
				agents = append(agents, [4]any{
					int64(runID), fmt.Sprintf("agent-other-%d-%d", runIndex, other), "", "",
				})
			}
			for _, agent := range agents {
				if err := tx.Exec(
					`INSERT INTO telemetry_agents (run_id, agent_id, parent_agent_id, workflow_run_id) VALUES (?, ?, ?, ?)`,
					agent[0], agent[1], agent[2], agent[3],
				).Error; err != nil {
					return fmt.Errorf("inserting plan agent: %w", err)
				}
			}

			for offset := 0; offset < eventsPerRun; offset++ {
				event := seededPlanEvent{id: nextID, runID: runID}
				nextID++
				switch {
				case offset < 60:
					event.name = "api_request"
					switch offset % 3 {
					case 0:
						event.agentID = root
					case 1:
						event.agentID = child
					default:
						event.agentID = leaf
					}
					if offset%2 == 0 {
						event.workflowRunID = workflow
					}
					event.attributed = ""
				case offset < 80:
					event.name = "api_request"
					event.agentID = fmt.Sprintf("agent-other-%d-0", runIndex)
					event.workflowRunID = workflow
					event.attributed = ""
				case offset < 100:
					event.name = "api_request"
					event.agentID = fmt.Sprintf("agent-other-%d-1", runIndex)
					event.workflowRunID = "wf-other"
					event.attributed = link
					event.linkID = 7
				case offset < 140:
					event.name = "api_request"
					event.agentID = fmt.Sprintf("agent-other-%d-%d", runIndex, offset%otherAgents)
					event.workflowRunID = "wf-other"
					event.attributed = overhead
				default:
					event.name = "user_prompt"
					event.agentID = root
					if offset%2 == 0 {
						event.workflowRunID = workflow
					}
					event.attributed = ""
				}
				events = append(events, event)

				if event.name == "api_request" {
					linkMatch := event.attributed == link && event.linkID == 7
					treeMatch := runIndex == 0 && treeAgents[event.agentID]
					if event.agentID == rootAgentID || event.workflowRunID == rootAgentID || treeMatch || linkMatch {
						agentExpected[event.id] = true
					}
					if event.agentID == rootWorkflowID || event.workflowRunID == rootWorkflowID || treeMatch || linkMatch {
						workflowExpected[event.id] = true
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed recompute plan data: %v", err)
	}

	// Insert events in batches with explicit IDs so expected IDs stay stable.
	for start := 0; start < len(events); start += eventBatchSize {
		end := min(start+eventBatchSize, len(events))
		batch := events[start:end]
		query := strings.Builder{}
		query.WriteString(`INSERT INTO telemetry_events (id, run_id, session_id, name, sequence, at, received_at, attrs, agent_id, workflow_run_id, attributed, link_id) VALUES `)
		args := make([]any, 0, len(batch)*12)
		for i, event := range batch {
			if i > 0 {
				query.WriteString(",")
			}
			query.WriteString("(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
			args = append(args,
				event.id, int64(event.runID), int64(event.runID), event.name, event.id, at, at,
				`{"input_tokens":10}`, event.agentID, event.workflowRunID, event.attributed, int64(event.linkID),
			)
		}
		if err := handle.Exec(query.String(), args...).Error; err != nil {
			t.Fatalf("insert plan events batch %d: %v", start, err)
		}
	}
	return agentExpected, workflowExpected
}

type queryCaptureLogger struct {
	logger.Interface
	sql string
}

func (l *queryCaptureLogger) LogMode(logger.LogLevel) logger.Interface { return l }

func (l *queryCaptureLogger) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	l.sql, _ = fc()
}

func explainLoadAffectedRequests(t *testing.T, handle *gorm.DB, query string) []string {
	t.Helper()
	if query == "" {
		t.Fatal("loadAffectedRequests did not log its SQL")
	}
	var plan []struct {
		Detail string `gorm:"column:detail"`
	}
	if err := handle.Raw("EXPLAIN QUERY PLAN " + query).Scan(&plan).Error; err != nil {
		t.Fatalf("explain query plan: %v", err)
	}
	details := make([]string, len(plan))
	for i, row := range plan {
		details[i] = row.Detail
	}
	return details
}

func requireNoTableScan(t *testing.T, details []string) {
	t.Helper()
	joined := strings.Join(details, "\n")
	for _, forbidden := range []string{
		"SCAN telemetry_events",
		"SCAN telemetry_agents",
		"SCAN e",
		"SCAN child",
	} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("query plan full-scans %q:\n%s", forbidden, joined)
		}
	}
}

func requirePlanDetail(t *testing.T, details []string, want string) {
	t.Helper()
	for _, detail := range details {
		if strings.Contains(detail, want) {
			return
		}
	}
	t.Fatalf("query plan missing %q:\n%s", want, strings.Join(details, "\n"))
}

// TestRecomputeQueryPlanUsesIndexes checks both root queries use the recompute indexes and stay fast on mixed data.
func TestRecomputeQueryPlanUsesIndexes(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	agentExpected, workflowExpected := seedRecomputePlanData(t, handle, base)

	cases := []struct {
		name          string
		kind          string
		ref           string
		expected      map[int64]bool
		requiredIndex []string
	}{
		{
			name:     "agent root",
			kind:     ledger.LinkAgent,
			ref:      "agent-root-0",
			expected: agentExpected,
			requiredIndex: []string{
				"idx_telemetry_agents_agent_id",
				"idx_telemetry_agents_run_parent",
				"idx_telemetry_events_name_id",
			},
		},
		{
			name:     "workflow root",
			kind:     ledger.LinkWorkflow,
			ref:      "wf-root-0",
			expected: workflowExpected,
			requiredIndex: []string{
				"idx_telemetry_agents_workflow_run_id",
				"idx_telemetry_agents_run_parent",
				"idx_telemetry_events_name_id",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			active := &activeLedgerUpdate{
				update: ledgerUpdate{
					key:    linkKey{kind: tc.kind, ref: tc.ref},
					linkID: 7,
				},
			}
			capture := &queryCaptureLogger{Interface: logger.Discard}
			start := time.Now()
			rows, err := loadAffectedRequests(handle.Session(&gorm.Session{Logger: capture}), active)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("loadAffectedRequests: %v", err)
			}
			details := explainLoadAffectedRequests(t, handle, capture.sql)
			requireNoTableScan(t, details)
			for _, want := range tc.requiredIndex {
				requirePlanDetail(t, details, want)
			}
			if elapsed >= 200*time.Millisecond {
				t.Fatalf("loadAffectedRequests took %v, want well below 200ms\n%s", elapsed, strings.Join(details, "\n"))
			}
			t.Logf("%s loadAffectedRequests returned %d rows in %v; plan:\n%s",
				tc.name, len(rows), elapsed, strings.Join(details, "\n"))

			got := make(map[int64]bool, len(rows))
			for _, row := range rows {
				got[row.ID] = true
			}
			if !reflect.DeepEqual(got, tc.expected) {
				t.Errorf("affected requests = %d rows, want %d matching seeded rows", len(got), len(tc.expected))
			}
		})
	}
}

// TestWriterTelemetryWriteFailureLeavesLedgerRegistrationWorking checks that ledger event recording and agent link registration still succeed while telemetry writes keep failing.
func TestWriterTelemetryWriteFailureLeavesLedgerRegistrationWorking(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	handle := openTelemetryLedgerTestDB(t)
	if err := handle.Exec(
		`INSERT INTO items (id, project_id, kind, title) VALUES (1, 1, 'unit', 'Ledger registration unit')`,
	).Error; err != nil {
		t.Fatalf("seed ledger item: %v", err)
	}
	routes := newLedgerTestRoutes(t, handle)
	env := newWriterEnvWithDB(t, base, DefaultRetention, handle, true)
	removeFailure := installTelemetryWriteFailure(t, handle)
	t.Cleanup(removeFailure)

	at := base.Add(-time.Minute)
	env.enqueueUserPrompt("key-telemetry-fail-1", 2, 1, at)
	env.start()
	if obs := env.store.next(t); obs.err == nil {
		t.Fatal("telemetry batch write succeeded while telemetry writes were failing")
	}
	env.waitForTimer(batchGap)
	if events := readEvents(t, handle); len(events) != 0 {
		t.Fatalf("events after failed telemetry write = %+v, want none", events)
	}

	status, body := callLedgerTestRoute(t, routes, "/ledger/record", map[string]any{
		"items": []string{"1"},
		"event": ledger.EventStarted,
	})
	if status != http.StatusOK {
		t.Fatalf("ledger.record status = %d body = %s, want %d", status, body, http.StatusOK)
	}
	status, body = callLedgerTestRoute(t, routes, "/ledger/link_agent", map[string]any{
		"item": "1",
		"kind": ledger.LinkAgent,
		"ref":  "a_live",
	})
	if status != http.StatusOK {
		t.Fatalf("ledger.link_agent status = %d body = %s, want %d", status, body, http.StatusOK)
	}
	if got := rowCount(t, handle, "events"); got != 1 {
		t.Fatalf("ledger events = %d, want 1", got)
	}
	if got := rowCount(t, handle, "agent_links"); got != 1 {
		t.Fatalf("ledger agent_links = %d, want 1", got)
	}
	if got := rowCount(t, handle, "ledger_changes"); got < 2 {
		t.Fatalf("ledger_changes = %d, want at least 2", got)
	}

	env.enqueueUserPrompt("key-telemetry-fail-2", 2, 2, at)
	env.clk.Advance(batchGap)
	env.waitForTimer(writerInterval)
	env.clk.Advance(writerInterval)
	if obs := env.store.next(t); obs.err == nil {
		t.Fatal("second telemetry batch write succeeded while telemetry writes were failing")
	}
	env.waitForTimer(batchGap)
	if events := readEvents(t, handle); len(events) != 0 {
		t.Fatalf("events after second failed telemetry write = %+v, want none", events)
	}
	if runs := readRuns(t, handle); len(runs) != 0 {
		t.Fatalf("runs after failed telemetry writes = %+v, want none", runs)
	}
	if got := rowCount(t, handle, "events"); got != 1 {
		t.Fatalf("ledger events after failed telemetry writes = %d, want 1", got)
	}
	if got := rowCount(t, handle, "agent_links"); got != 1 {
		t.Fatalf("ledger agent_links after failed telemetry writes = %d, want 1", got)
	}
	removeFailure()
	env.stop()
}
