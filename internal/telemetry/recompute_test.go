package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"runtime"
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
			tokenTotal := token.value * int64(count)
			if token.name != tokenTypeInput && tokenTotal == 0 {
				continue
			}
			var requestTotal int64
			if token.name == tokenTypeInput {
				requestTotal = int64(count)
			}
			if splitErr := tx.Exec(
				`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
				int64(sid), day, attributed, token.name, tokenTotal, requestTotal,
			).Error; splitErr != nil {
				return fmt.Errorf("inserting bulk split: %w", splitErr)
			}
			if attributed == link && linkID != 0 {
				if linkErr := tx.Exec(
					`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
					int64(linkID), int64(sid), day, token.name, tokenTotal, requestTotal,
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
	requireLinkTokenRequestSum(t, env.db, 7, 1, day, 1)
	requireDailySplitRequestSum(t, env.db, 1, day, link, 1)

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	if event := eventBySequence(t, env.db, 1); event.Attributed != unattributed || event.LinkID != 0 {
		t.Fatalf("after unlink: attribution = (%q, %d), want (unattributed, 0)", event.Attributed, event.LinkID)
	}
	requireLedgerSeq(t, env.db, 2)
	requireLinkTokenRows(t, env.db, nil)
	requireDailySplitRows(t, env.db, dailySplitRowsFor(1, day, unattributed, 1, tokens))
	requireLinkTokenRequestSum(t, env.db, 7, 1, day, 0)
	requireLinkTokenRequestSum(t, env.db, 8, 1, day, 0)
	requireDailySplitRequestSum(t, env.db, 1, day, link, 0)
	requireDailySplitRequestSum(t, env.db, 1, day, unattributed, 1)

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	if event := eventBySequence(t, env.db, 1); event.Attributed != link || event.LinkID != 8 {
		t.Fatalf("after relink: attribution = (%q, %d), want (link, 8)", event.Attributed, event.LinkID)
	}
	requireLedgerSeq(t, env.db, 3)
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(8, 1, day, 1, tokens))
	requireDailySplitRows(t, env.db, dailySplitRowsFor(1, day, link, 1, tokens))
	requireLinkTokenRequestSum(t, env.db, 7, 1, day, 0)
	requireLinkTokenRequestSum(t, env.db, 8, 1, day, 1)
	requireDailySplitRequestSum(t, env.db, 1, day, link, 1)
	requireDailySplitRequestSum(t, env.db, 1, day, unattributed, 0)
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
	requireLinkTokenRequestSum(t, env.db, 7, 1, oldDay, 1)
	requireLinkTokenRequestSum(t, env.db, 7, 1, recentDay, 0)
	requireLinkTokenRequestSum(t, env.db, 11, 2, oldDay, 0)
	requireDailySplitRequestSum(t, env.db, 1, oldDay, link, 1)
	requireDailySplitRequestSum(t, env.db, 1, oldDay, unattributed, 0)
	requireDailySplitRequestSum(t, env.db, 1, recentDay, link, 0)
	requireDailySplitRequestSum(t, env.db, 1, recentDay, unattributed, 1)
	requireDailySplitRequestSum(t, env.db, 2, oldDay, unattributed, 1)

	env.clk.Advance(batchGap)
	env.waitForTimer(batchGap)
	requireLedgerSeq(t, env.db, 2)
	requireLinkTokenRows(t, env.db, linkTokenRowsFor(7, 1, oldDay, 1, oldTokens))
	requireLinkTokenRequestSum(t, env.db, 7, 1, oldDay, 1)
	requireLinkTokenRequestSum(t, env.db, 11, 2, oldDay, 0)
	requireDailySplitRequestSum(t, env.db, 1, oldDay, link, 1)
	requireDailySplitRequestSum(t, env.db, 1, recentDay, unattributed, 1)
	requireDailySplitRequestSum(t, env.db, 2, oldDay, unattributed, 1)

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

const (
	recomputeProfileRunCount       = 40
	recomputeProfileEventsPerRun   = 250
	recomputeProfileLinkID         = ledger.LinkID(7)
	recomputeProfileEventBatchSize = 500
)

type recomputeProfileRun struct {
	runID    RunID
	root     string
	child    string
	leaf     string
	workflow string
}

type recomputeProfileData struct {
	runs   []recomputeProfileRun
	events []seededPlanEvent
}

func openTelemetryProfileDB(t testing.TB) *gorm.DB {
	t.Helper()
	return telemetryTestDB(t).Open(t, telemetryTestMigrationsModule(loadMigrationFiles(t)))
}

func seedRecomputeProfileData(t testing.TB, handle *gorm.DB, base time.Time, runCount, eventsPerRun int) recomputeProfileData {
	t.Helper()
	at := base.Add(-time.Minute)
	otherAgents := 8
	data := recomputeProfileData{runs: make([]recomputeProfileRun, 0, runCount)}

	err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
		var maxID int64
		if err := tx.Raw(`SELECT COALESCE(MAX(id), 0) FROM telemetry_events`).Scan(&maxID).Error; err != nil {
			return fmt.Errorf("loading recompute profile max event id: %w", err)
		}
		events := make([]seededPlanEvent, 0, runCount*eventsPerRun)
		for runIndex := 0; runIndex < runCount; runIndex++ {
			var runID RunID
			if err := tx.Raw(
				`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at) VALUES (?, ?, ?) RETURNING id`,
				runIndex+1, at, at,
			).Scan(&runID).Error; err != nil {
				return fmt.Errorf("inserting recompute profile run: %w", err)
			}
			run := recomputeProfileRun{
				runID:    runID,
				root:     fmt.Sprintf("agent-root-%d", runIndex),
				child:    fmt.Sprintf("agent-child-%d", runIndex),
				leaf:     fmt.Sprintf("agent-leaf-%d", runIndex),
				workflow: fmt.Sprintf("wf-root-%d", runIndex),
			}
			agents := [][4]any{
				{int64(runID), run.root, "", run.workflow},
				{int64(runID), run.child, run.root, ""},
				{int64(runID), run.leaf, run.child, ""},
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
					return fmt.Errorf("inserting recompute profile agent: %w", err)
				}
			}
			data.runs = append(data.runs, run)

			for offset := 0; offset < eventsPerRun; offset++ {
				event := seededPlanEvent{id: maxID + int64(len(events)) + 1, runID: runID}
				otherAgent := fmt.Sprintf("agent-other-%d-%d", runIndex, offset%otherAgents)
				switch {
				case offset < 20:
					event.name = "api_request"
					switch offset % 4 {
					case 0:
						event.agentID = run.root
						event.workflowRunID = run.workflow
					case 1:
						event.agentID = run.child
						event.workflowRunID = run.workflow
					case 2:
						event.agentID = run.leaf
					default:
						event.agentID = otherAgent
						event.workflowRunID = "wf-other"
					}
				case offset < 24:
					event.name = "api_request"
					event.agentID = otherAgent
					event.workflowRunID = "wf-other"
					event.attributed = link
					event.linkID = recomputeProfileLinkID
				case offset < 60:
					event.name = "api_request"
					event.agentID = otherAgent
					event.workflowRunID = "wf-other"
				case offset < 80:
					event.name = "user_prompt"
					event.agentID = run.root
					event.workflowRunID = run.workflow
				default:
					event.name = "api_request"
					event.agentID = otherAgent
					event.workflowRunID = "wf-other"
					event.attributed = overhead
				}
				events = append(events, event)
			}
		}

		for start := 0; start < len(events); start += recomputeProfileEventBatchSize {
			end := min(start+recomputeProfileEventBatchSize, len(events))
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
			if err := tx.Exec(query.String(), args...).Error; err != nil {
				return fmt.Errorf("inserting recompute profile events batch %d: %w", start, err)
			}
		}
		data.events = events
		return nil
	})
	if err != nil {
		t.Fatalf("seed recompute profile data: %v", err)
	}
	return data
}

func (d recomputeProfileData) expectedAffectedIDs(kind, ref string, linkID ledger.LinkID, cursor int64) []int64 {
	type treeKey struct {
		runID   RunID
		agentID string
	}
	tree := make(map[treeKey]bool)
	add := func(run recomputeProfileRun, agents ...string) {
		for _, agentID := range agents {
			tree[treeKey{runID: run.runID, agentID: agentID}] = true
		}
	}
	for _, run := range d.runs {
		switch kind {
		case ledger.LinkWorkflow:
			if run.workflow == ref {
				add(run, run.root, run.child, run.leaf)
			}
		case ledger.LinkAgent:
			switch ref {
			case run.root:
				add(run, run.root, run.child, run.leaf)
			case run.child:
				add(run, run.child, run.leaf)
			case run.leaf:
				add(run, run.leaf)
			}
		}
	}

	ids := make([]int64, 0)
	for _, event := range d.events {
		if event.name != "api_request" || event.id <= cursor {
			continue
		}
		inTree := tree[treeKey{runID: event.runID, agentID: event.agentID}]
		if event.agentID == ref || event.workflowRunID == ref || inTree ||
			(event.attributed == link && event.linkID == linkID) {
			ids = append(ids, event.id)
		}
	}
	return ids
}

// TestRecomputeAffectedRequestsProfile reproduces the affected-request recompute query at representative volume.
func TestRecomputeAffectedRequestsProfile(t *testing.T) {
	t.Parallel()
	handle := openTelemetryProfileDB(t).Session(&gorm.Session{Logger: logger.Discard})
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	data := seedRecomputeProfileData(t, handle, base, recomputeProfileRunCount, recomputeProfileEventsPerRun)

	apiRequests := 0
	for _, event := range data.events {
		if event.name == "api_request" {
			apiRequests++
		}
	}
	if len(data.events) != recomputeProfileRunCount*recomputeProfileEventsPerRun {
		t.Fatalf("seeded %d events, want %d", len(data.events), recomputeProfileRunCount*recomputeProfileEventsPerRun)
	}
	t.Logf("recompute profile data: %d runs, %d events, %d api_request", len(data.runs), len(data.events), apiRequests)

	middleCursor := data.events[len(data.events)/2].id
	endCursor := data.events[len(data.events)-500].id
	cases := []struct {
		name   string
		kind   string
		ref    string
		linkID ledger.LinkID
		cursor int64
	}{
		{name: "agent root cursor start", kind: ledger.LinkAgent, ref: "agent-root-0", linkID: recomputeProfileLinkID, cursor: 0},
		{name: "agent root cursor middle", kind: ledger.LinkAgent, ref: "agent-root-0", linkID: recomputeProfileLinkID, cursor: middleCursor},
		{name: "agent root cursor end", kind: ledger.LinkAgent, ref: "agent-root-0", linkID: recomputeProfileLinkID, cursor: endCursor},
		{name: "workflow root cursor start", kind: ledger.LinkWorkflow, ref: "wf-root-0", linkID: recomputeProfileLinkID, cursor: 0},
		{name: "agent displaced subtree", kind: ledger.LinkAgent, ref: "agent-child-0", linkID: recomputeProfileLinkID, cursor: 0},
		{name: "link attributed branch only", kind: ledger.LinkAgent, ref: "missing-agent", linkID: recomputeProfileLinkID, cursor: 0},
		{name: "no match cursor start", kind: ledger.LinkAgent, ref: "missing-agent", linkID: ledger.LinkID(999999), cursor: 0},
		{name: "no match cursor middle", kind: ledger.LinkAgent, ref: "missing-agent", linkID: ledger.LinkID(999999), cursor: middleCursor},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			active := &activeLedgerUpdate{
				update:   ledgerUpdate{key: linkKey{kind: tc.kind, ref: tc.ref}, linkID: tc.linkID},
				cursorID: tc.cursor,
			}
			capture := &queryCaptureLogger{Interface: logger.Discard}
			start := time.Now()
			rows, err := loadAffectedRequests(handle.Session(&gorm.Session{Logger: capture}), active)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("loadAffectedRequests: %v", err)
			}

			details := explainLoadAffectedRequests(t, handle, capture.sql)
			rootIndex := "idx_telemetry_agents_agent_id"
			if tc.kind == ledger.LinkWorkflow {
				rootIndex = "idx_telemetry_agents_workflow_run_id"
			}
			want := data.expectedAffectedIDs(tc.kind, tc.ref, tc.linkID, tc.cursor)
			checkAffectedRequests(t, tc.name, details, rootIndex, rows, want, elapsed)
			t.Logf("%s: cursor=%d\nplan:\n%s", tc.name, tc.cursor, strings.Join(details, "\n"))
		})
	}
}

func BenchmarkLoadAffectedRequestsProfile(b *testing.B) {
	handle := openTelemetryProfileDB(b).Session(&gorm.Session{Logger: logger.Discard})
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	_ = seedRecomputeProfileData(b, handle, base, 200, 500)

	for _, tc := range []struct {
		name   string
		kind   string
		ref    string
		linkID ledger.LinkID
	}{
		{name: "agent root", kind: ledger.LinkAgent, ref: "agent-root-0", linkID: recomputeProfileLinkID},
		{name: "workflow root", kind: ledger.LinkWorkflow, ref: "wf-root-0", linkID: recomputeProfileLinkID},
		{name: "no match", kind: ledger.LinkAgent, ref: "missing-agent", linkID: ledger.LinkID(999999)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			active := &activeLedgerUpdate{
				update: ledgerUpdate{key: linkKey{kind: tc.kind, ref: tc.ref}, linkID: tc.linkID},
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rows, err := loadAffectedRequests(handle, active)
				if err != nil {
					b.Fatalf("loadAffectedRequests: %v", err)
				}
				_ = rows
			}
		})
	}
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

type failReporter interface {
	Helper()
	Fatalf(format string, args ...any)
	Logf(format string, args ...any)
}

func checkAffectedRequests(r failReporter, name string, details []string, rootIndex string, rows []eventRow, want []int64, elapsed time.Duration) {
	r.Helper()
	requireAffectedRequestPlan(r, details, rootIndex)
	if len(rows) != len(want) {
		r.Fatalf("rows = %d, want %d", len(rows), len(want))
	}
	for i, row := range rows {
		if row.ID != want[i] {
			r.Fatalf("row %d id = %d, want %d", i, row.ID, want[i])
		}
	}
	r.Logf("%s: rows=%d elapsed=%v", name, len(rows), elapsed)
}

// failureRecorder records Fatalf calls and stops the calling goroutine like testing.T does.
type failureRecorder struct {
	messages []string
}

func (f *failureRecorder) Helper() {}

func (f *failureRecorder) Logf(string, ...any) {}

func (f *failureRecorder) Fatalf(format string, args ...any) {
	f.messages = append(f.messages, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

func runAffectedRequestsCheck(details []string, rows []eventRow, want []int64, elapsed time.Duration) []string {
	recorder := &failureRecorder{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		checkAffectedRequests(recorder, "case", details, "idx_telemetry_agents_agent_id", rows, want, elapsed)
	}()
	<-done
	return recorder.messages
}

var passingAffectedRequestPlan = []string{
	"SEARCH a USING INDEX idx_telemetry_agents_agent_id (agent_id=?)",
	"SEARCH a USING INDEX idx_telemetry_agents_run_parent (run_id=? AND parent_agent_id=?)",
	"SEARCH e USING INDEX idx_telemetry_events_name_agent_id_id (name=? AND agent_id=?)",
	"SEARCH e USING INDEX idx_telemetry_events_name_workflow_run_id_id (name=? AND workflow_run_id=?)",
	"SEARCH e USING INDEX idx_telemetry_events_run_agent_name_id (run_id=? AND agent_id=? AND name=?)",
	"SEARCH e USING INDEX idx_telemetry_events_name_attributed_link_id_id (name=? AND attributed=? AND link_id=?)",
}

// TestRecomputeCheckAffectedRequestsIgnoresElapsed checks a correct plan and correct rows pass however long the query took.
func TestRecomputeCheckAffectedRequestsIgnoresElapsed(t *testing.T) {
	t.Parallel()
	rows := []eventRow{{ID: 1}, {ID: 2}}
	if messages := runAffectedRequestsCheck(passingAffectedRequestPlan, rows, []int64{1, 2}, time.Hour); len(messages) != 0 {
		t.Fatalf("check failed for a correct plan and rows: %q", messages)
	}
}

// TestRecomputeCheckAffectedRequestsReportsWrongPlan checks a plan missing a required index fails the check.
func TestRecomputeCheckAffectedRequestsReportsWrongPlan(t *testing.T) {
	t.Parallel()
	plan := append([]string(nil), passingAffectedRequestPlan[:len(passingAffectedRequestPlan)-1]...)
	rows := []eventRow{{ID: 1}}
	messages := runAffectedRequestsCheck(plan, rows, []int64{1}, time.Millisecond)
	if len(messages) != 1 || !strings.Contains(messages[0], "query plan missing") {
		t.Fatalf("messages = %q, want one missing-plan failure", messages)
	}
}

// TestRecomputeCheckAffectedRequestsReportsWrongRows checks a wrong row count or row id fails the check.
func TestRecomputeCheckAffectedRequestsReportsWrongRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		rows    []eventRow
		want    []int64
		message string
	}{
		{name: "count", rows: []eventRow{{ID: 1}}, want: []int64{1, 2}, message: "rows = 1, want 2"},
		{name: "id", rows: []eventRow{{ID: 1}, {ID: 3}}, want: []int64{1, 2}, message: "row 1 id = 3, want 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			messages := runAffectedRequestsCheck(passingAffectedRequestPlan, tc.rows, tc.want, time.Millisecond)
			if len(messages) != 1 || messages[0] != tc.message {
				t.Fatalf("messages = %q, want [%q]", messages, tc.message)
			}
		})
	}
}

func requireNoTableScan(t failReporter, details []string) {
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

func requireAffectedRequestPlan(t failReporter, details []string, rootIndexes ...string) {
	t.Helper()
	requireNoTableScan(t, details)
	requireNoPlanDetail(t, details, "idx_telemetry_events_name_id")
	for _, want := range []string{
		"idx_telemetry_agents_run_parent",
		"idx_telemetry_events_name_agent_id_id",
		"idx_telemetry_events_name_workflow_run_id_id",
		"idx_telemetry_events_run_agent_name_id",
		"idx_telemetry_events_name_attributed_link_id_id",
	} {
		requirePlanDetail(t, details, want)
	}
	for _, want := range rootIndexes {
		requirePlanDetail(t, details, want)
	}
}

func requirePlanDetail(t failReporter, details []string, want string) {
	t.Helper()
	for _, detail := range details {
		if strings.Contains(detail, want) {
			return
		}
	}
	t.Fatalf("query plan missing %q:\n%s", want, strings.Join(details, "\n"))
}

func requireNoPlanDetail(t failReporter, details []string, forbidden string) {
	t.Helper()
	for _, detail := range details {
		if strings.Contains(detail, forbidden) {
			t.Fatalf("query plan unexpectedly uses %q:\n%s", forbidden, strings.Join(details, "\n"))
		}
	}
}

// TestRecomputeAffectedRequestsDeduplicatesBranches checks an event matched by several branches is returned once in id order and respects the cursor.
func TestRecomputeAffectedRequestsDeduplicatesBranches(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	at := normalizeTime(base.Add(-time.Minute))
	runID := seedBackfillRun(t, handle, 1, at)
	if err := handle.Exec(
		`INSERT INTO telemetry_agents (run_id, agent_id, parent_agent_id, workflow_run_id) VALUES (?, ?, ?, ?), (?, ?, ?, ?)`,
		runID, "agent-root", "", "wf-root",
		runID, "agent-child", "agent-root", "",
	).Error; err != nil {
		t.Fatalf("seed agents: %v", err)
	}

	type seededRequest struct {
		name          string
		agentID       string
		workflowRunID string
		attributed    string
		linkID        int64
	}
	requests := []seededRequest{
		{name: "api_request", agentID: "agent-root", workflowRunID: "wf-root", attributed: link, linkID: 7},
		{name: "api_request", agentID: "agent-child", workflowRunID: "wf-root"},
		{name: "api_request", agentID: "agent-other", attributed: link, linkID: 7},
		{name: "api_request", agentID: "agent-other", workflowRunID: "wf-other", attributed: link, linkID: 8},
		{name: "user_prompt", agentID: "agent-root", workflowRunID: "wf-root", attributed: link, linkID: 7},
		{name: "api_request", agentID: "agent-other", workflowRunID: "wf-root", attributed: overhead},
	}
	ids := make([]int64, len(requests))
	for i, request := range requests {
		if err := handle.Raw(
			`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs, agent_id, workflow_run_id, attributed, link_id)
			 VALUES (?, 1, ?, ?, ?, ?, '{"input_tokens":10}', ?, ?, ?, ?) RETURNING id`,
			runID, request.name, int64(i+1), at, at, request.agentID, request.workflowRunID, request.attributed, request.linkID,
		).Scan(&ids[i]).Error; err != nil {
			t.Fatalf("seed request %d: %v", i, err)
		}
	}

	loadIDs := func(kind, ref string, linkID ledger.LinkID, cursor int64) []int64 {
		t.Helper()
		active := &activeLedgerUpdate{
			update:   ledgerUpdate{key: linkKey{kind: kind, ref: ref}, linkID: linkID},
			cursorID: cursor,
		}
		rows, err := loadAffectedRequests(handle, active)
		if err != nil {
			t.Fatalf("loadAffectedRequests: %v", err)
		}
		got := make([]int64, len(rows))
		for i, row := range rows {
			got[i] = row.ID
		}
		return got
	}

	cases := []struct {
		name   string
		kind   string
		ref    string
		linkID ledger.LinkID
		cursor int64
		want   []int64
	}{
		{name: "agent root", kind: ledger.LinkAgent, ref: "agent-root", linkID: 7, want: []int64{ids[0], ids[1], ids[2]}},
		{name: "workflow root", kind: ledger.LinkWorkflow, ref: "wf-root", linkID: 7, want: []int64{ids[0], ids[1], ids[2], ids[5]}},
		{name: "agent cursor", kind: ledger.LinkAgent, ref: "agent-root", linkID: 7, cursor: ids[1], want: []int64{ids[2]}},
		{name: "workflow cursor", kind: ledger.LinkWorkflow, ref: "wf-root", linkID: 7, cursor: ids[1], want: []int64{ids[2], ids[5]}},
	}
	for _, tc := range cases {
		if got := loadIDs(tc.kind, tc.ref, tc.linkID, tc.cursor); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s IDs = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestRecomputeAffectedRequestsLimitsAndAdvancesCursor checks the query caps a page at recomputeBatchSize+1 distinct ids and resumes after the last one.
func TestRecomputeAffectedRequestsLimitsAndAdvancesCursor(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	const total = recomputeBatchSize + 2
	seedBulkRequests(t, handle, 1, total, base.Add(-time.Minute), "agent-bulk", Tokens{Input: 10}, link, recomputeProfileLinkID)

	var dbIDs []int64
	if err := handle.Raw(`SELECT id FROM telemetry_events WHERE name = 'api_request' ORDER BY id`).Scan(&dbIDs).Error; err != nil {
		t.Fatalf("load seeded event ids: %v", err)
	}
	if len(dbIDs) != total {
		t.Fatalf("seeded event ids = %d, want %d", len(dbIDs), total)
	}

	active := &activeLedgerUpdate{
		update: ledgerUpdate{key: linkKey{kind: ledger.LinkAgent, ref: "agent-bulk"}, linkID: recomputeProfileLinkID},
	}
	rows, err := loadAffectedRequests(handle, active)
	if err != nil {
		t.Fatalf("loadAffectedRequests: %v", err)
	}
	if len(rows) != recomputeBatchSize+1 {
		t.Fatalf("rows = %d, want %d", len(rows), recomputeBatchSize+1)
	}
	for i, row := range rows {
		if row.ID != dbIDs[i] {
			t.Fatalf("row %d id = %d, want %d", i, row.ID, dbIDs[i])
		}
	}

	active.cursorID = rows[len(rows)-1].ID
	rest, err := loadAffectedRequests(handle, active)
	if err != nil {
		t.Fatalf("loadAffectedRequests after cursor: %v", err)
	}
	if len(rest) != 1 || rest[0].ID != dbIDs[len(dbIDs)-1] {
		t.Fatalf("rows after cursor = %+v, want one row with id %d", rest, dbIDs[len(dbIDs)-1])
	}
}

// TestRecomputeQueryPlanUsesIndexes checks both root queries use the recompute indexes on mixed data and logs their elapsed time.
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
			},
		},
		{
			name:     "workflow root",
			kind:     ledger.LinkWorkflow,
			ref:      "wf-root-0",
			expected: workflowExpected,
			requiredIndex: []string{
				"idx_telemetry_agents_workflow_run_id",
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
			requireAffectedRequestPlan(t, details, tc.requiredIndex...)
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
