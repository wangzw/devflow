package telemetry

import (
	"strconv"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	telemetrysvc "github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit"
)

const attributionProject = "example/attribution"

func newAttributionHarness(t *testing.T) *testkit.Harness {
	t.Helper()
	h := newTelemetryHarness(t, testkit.WithTimeout(2*time.Minute))
	h.Register(attributionProject)
	h.Settle()
	return h
}

func addTokens(a, b telemetrysvc.Tokens) telemetrysvc.Tokens {
	return telemetrysvc.Tokens{
		Input:         a.Input + b.Input,
		Output:        a.Output + b.Output,
		CacheRead:     a.CacheRead + b.CacheRead,
		CacheCreation: a.CacheCreation + b.CacheCreation,
	}
}

func scaleTokens(tokens telemetrysvc.Tokens, factor int64) telemetrysvc.Tokens {
	return telemetrysvc.Tokens{
		Input:         tokens.Input * factor,
		Output:        tokens.Output * factor,
		CacheRead:     tokens.CacheRead * factor,
		CacheCreation: tokens.CacheCreation * factor,
	}
}

func telemetryLinkTokenRequestSum(t testing.TB, h *testkit.Harness, linkID ledger.LinkID, sessionID int64, day telemetrysvc.Day) int64 {
	t.Helper()
	var sum int64
	if err := h.DB().Raw(
		`SELECT COALESCE(SUM(requests), 0) FROM telemetry_link_tokens WHERE link_id = ? AND session_id = ? AND day = ?`,
		int64(linkID), sessionID, string(day),
	).Scan(&sum).Error; err != nil {
		t.Fatalf("sum link token requests for link %d session %d day %s: %v", linkID, sessionID, day, err)
	}
	return sum
}

func telemetryDailySplitRequestSum(t testing.TB, h *testkit.Harness, sessionID int64, day telemetrysvc.Day, attributed string) int64 {
	t.Helper()
	var sum int64
	if err := h.DB().Raw(
		`SELECT COALESCE(SUM(requests), 0) FROM telemetry_daily_split WHERE session_id = ? AND day = ? AND attributed = ?`,
		sessionID, string(day), attributed,
	).Scan(&sum).Error; err != nil {
		t.Fatalf("sum daily split requests for session %d day %s attributed %q: %v", sessionID, day, attributed, err)
	}
	return sum
}

// TestTelemetryAttributionNestedLinks checks that a workflow run, its agent
// and a linked child agent attribute to the nearest registered link without
// double counting, while the main session and an unregistered agent stay apart.
func TestTelemetryAttributionNestedLinks(t *testing.T) {
	h := newAttributionHarness(t)
	defer stopHarnessWithClock(t, h)
	engineer := h.Session(attributionProject, "engineer-1")
	unit := ledgerCreateItems(t, engineer, []map[string]any{
		{"kind": "unit", "title": "Attribution unit"},
	})[0]
	workItem := ledgerCreateItems(t, engineer, []map[string]any{
		{"kind": "work-item", "title": "Attribution work item", "parent": strconv.FormatInt(unit, 10)},
	})[0]
	workflowLink := ledgerLinkAgent(t, engineer, unit, "workflow", "wf_3a9c")
	flushTelemetry(t, h)
	childLink := ledgerLinkAgent(t, engineer, workItem, "agent", "a5d0")
	flushTelemetry(t, h)

	at := h.Clock().Now().Add(-time.Minute)
	tokensWorkflow := telemetrysvc.Tokens{Input: 100, Output: 10, CacheRead: 20, CacheCreation: 5}
	tokensParent := telemetrysvc.Tokens{Input: 200, Output: 20, CacheRead: 30, CacheCreation: 10}
	tokensChild := telemetrysvc.Tokens{Input: 1000, Output: 100, CacheRead: 200, CacheCreation: 50}
	tokensMain := telemetrysvc.Tokens{Input: 3000, Output: 300, CacheRead: 400, CacheCreation: 100}
	tokensUnregistered := telemetrysvc.Tokens{Input: 2000, Output: 200, CacheRead: 100, CacheCreation: 50}
	exportLogRecords(t, engineer,
		apiRequestRecord(1, at, tokensWorkflow, "", "", "wf_3a9c"),
		apiRequestRecord(2, at, tokensParent, "a41c", "", "wf_3a9c"),
		apiRequestRecord(3, at, tokensChild, "a5d0", "a41c", "wf_3a9c"),
		apiRequestRecord(4, at, tokensMain, "", "", ""),
		apiRequestRecord(5, at, tokensUnregistered, "a9b1", "", ""),
	)
	flushTelemetryUntil(t, h, "nested attribution requests written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") == 5
	})

	sid := sessionIDByName(t, h.DB(), "engineer-1")
	rows := telemetryAttributionRows(t, h, sid)
	wantRows := map[int64]struct {
		attributed string
		linkID     ledger.LinkID
	}{
		1: {"link", workflowLink},
		2: {"link", workflowLink},
		3: {"link", childLink},
		4: {"overhead", 0},
		5: {"unattributed", 0},
	}
	if len(rows) != len(wantRows) {
		t.Fatalf("attributed request rows = %+v, want %d", rows, len(wantRows))
	}
	for _, row := range rows {
		want, ok := wantRows[row.Sequence]
		if !ok {
			t.Fatalf("unexpected request row %+v", row)
		}
		if row.Name != "api_request" || row.Attributed != want.attributed || row.LinkID != want.linkID {
			t.Errorf("request %d attribution = (%s, %s, %d), want (api_request, %s, %d)",
				row.Sequence, row.Name, row.Attributed, row.LinkID, want.attributed, want.linkID)
		}
	}

	links := queryLinkTokens(t, h, []ledger.LinkID{workflowLink, childLink})
	wantWorkflow := addTokens(tokensWorkflow, tokensParent)
	if links[workflowLink] != wantWorkflow {
		t.Errorf("workflow link tokens = %+v, want %+v", links[workflowLink], wantWorkflow)
	}
	if links[childLink] != tokensChild {
		t.Errorf("child link tokens = %+v, want %+v", links[childLink], tokensChild)
	}
	day := telemetryLocalDay(at)
	usage := querySessionUsage(t, h, []session.SessionID{session.SessionID(sid)}, day, day)[session.SessionID(sid)]
	wantAttributed := addTokens(wantWorkflow, tokensChild)
	if usage.Attributed != wantAttributed {
		t.Errorf("session attributed tokens = %+v, want %+v", usage.Attributed, wantAttributed)
	}
	if usage.Overhead != tokensMain {
		t.Errorf("session overhead tokens = %+v, want %+v", usage.Overhead, tokensMain)
	}
	if usage.Unattributed != tokensUnregistered {
		t.Errorf("session unattributed tokens = %+v, want %+v", usage.Unattributed, tokensUnregistered)
	}
	if usage.Requests != 5 {
		t.Errorf("session requests = %d, want 5", usage.Requests)
	}
	if unitTotal := addTokens(links[workflowLink], links[childLink]); unitTotal != usage.Attributed {
		t.Errorf("unit total = %+v, want session attributed %+v", unitTotal, usage.Attributed)
	}
	if got := telemetryLinkTokenRequestSum(t, h, workflowLink, int64(sid), day); got != 2 {
		t.Errorf("workflow link request sum = %d, want 2", got)
	}
	if got := telemetryLinkTokenRequestSum(t, h, childLink, int64(sid), day); got != 1 {
		t.Errorf("child link request sum = %d, want 1", got)
	}
	if got := telemetryDailySplitRequestSum(t, h, int64(sid), day, "link"); got != 3 {
		t.Errorf("split link request sum = %d, want 3", got)
	}
	if got := telemetryDailySplitRequestSum(t, h, int64(sid), day, "overhead"); got != 1 {
		t.Errorf("split overhead request sum = %d, want 1", got)
	}
	if got := telemetryDailySplitRequestSum(t, h, int64(sid), day, "unattributed"); got != 1 {
		t.Errorf("split unattributed request sum = %d, want 1", got)
	}
}

// TestTelemetryAttributionAncestorAgentLink checks that a child agent request
// attributes to a linked ancestor agent, and then to its own link once registered.
func TestTelemetryAttributionAncestorAgentLink(t *testing.T) {
	h := newAttributionHarness(t)
	defer stopHarnessWithClock(t, h)
	engineer := h.Session(attributionProject, "engineer-1")
	unit := ledgerCreateItems(t, engineer, []map[string]any{
		{"kind": "unit", "title": "Ancestor attribution unit"},
	})[0]
	workItem := ledgerCreateItems(t, engineer, []map[string]any{
		{"kind": "work-item", "title": "Child attribution work item", "parent": strconv.FormatInt(unit, 10)},
	})[0]
	parentLink := ledgerLinkAgent(t, engineer, unit, "agent", "a_parent")
	flushTelemetry(t, h)

	at := h.Clock().Now().Add(-time.Minute)
	parentTokens := telemetrysvc.Tokens{Input: 100, Output: 10, CacheRead: 20, CacheCreation: 5}
	childTokens := telemetrysvc.Tokens{Input: 200, Output: 20, CacheRead: 30, CacheCreation: 10}
	exportLogRecords(t, engineer,
		apiRequestRecord(1, at, parentTokens, "a_parent", "", ""),
		apiRequestRecord(2, at, childTokens, "a_child", "a_parent", ""),
	)
	flushTelemetryUntil(t, h, "ancestor and child requests written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") == 2
	})
	wantBoth := addTokens(parentTokens, childTokens)
	if got := queryLinkTokens(t, h, []ledger.LinkID{parentLink})[parentLink]; got != wantBoth {
		t.Fatalf("ancestor link tokens = %+v, want %+v", got, wantBoth)
	}

	childLink := ledgerLinkAgent(t, engineer, workItem, "agent", "a_child")
	flushTelemetryUntil(t, h, "child request recalculated to direct link", func() bool {
		links := queryLinkTokens(t, h, []ledger.LinkID{parentLink, childLink})
		return links[parentLink] == parentTokens && links[childLink] == childTokens
	})
	sid := sessionIDByName(t, h.DB(), "engineer-1")
	day := telemetryLocalDay(at)
	usage := querySessionUsage(t, h, []session.SessionID{session.SessionID(sid)}, day, day)[session.SessionID(sid)]
	if usage.Attributed != wantBoth || usage.Overhead != (telemetrysvc.Tokens{}) ||
		usage.Unattributed != (telemetrysvc.Tokens{}) || usage.Requests != 2 {
		t.Errorf("session usage = %+v, want attributed %+v and 2 requests", usage, wantBoth)
	}
}

// TestTelemetryAttributionUnitRelaunchAddsLinks checks that a new workflow link
// registered on the same unit after relaunch adds to the unit's token total.
func TestTelemetryAttributionUnitRelaunchAddsLinks(t *testing.T) {
	h := newAttributionHarness(t)
	defer stopHarnessWithClock(t, h)
	engineer := h.Session(attributionProject, "engineer-1")
	unit := ledgerCreateItems(t, engineer, []map[string]any{
		{"kind": "unit", "title": "Relaunched unit"},
	})[0]
	at := h.Clock().Now().Add(-time.Minute)
	firstTokens := telemetrysvc.Tokens{Input: 400, Output: 40, CacheRead: 50, CacheCreation: 10}
	secondTokens := telemetrysvc.Tokens{Input: 500, Output: 50, CacheRead: 60, CacheCreation: 20}

	firstLink := ledgerLinkAgent(t, engineer, unit, "workflow", "wf_first")
	flushTelemetry(t, h)
	exportLogRecords(t, engineer, apiRequestRecord(1, at, firstTokens, "a_first", "", "wf_first"))
	flushTelemetryUntil(t, h, "first unit workflow request written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") == 1
	})

	secondLink := ledgerLinkAgent(t, engineer, unit, "workflow", "wf_second")
	flushTelemetry(t, h)
	exportLogRecords(t, engineer, apiRequestRecord(2, at, secondTokens, "a_second", "", "wf_second"))
	flushTelemetryUntil(t, h, "second unit workflow request written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") == 2
	})

	links := queryLinkTokens(t, h, []ledger.LinkID{firstLink, secondLink})
	if links[firstLink] != firstTokens {
		t.Errorf("first link tokens = %+v, want %+v", links[firstLink], firstTokens)
	}
	if links[secondLink] != secondTokens {
		t.Errorf("second link tokens = %+v, want %+v", links[secondLink], secondTokens)
	}
	sid := sessionIDByName(t, h.DB(), "engineer-1")
	day := telemetryLocalDay(at)
	usage := querySessionUsage(t, h, []session.SessionID{session.SessionID(sid)}, day, day)[session.SessionID(sid)]
	wantUnit := addTokens(firstTokens, secondTokens)
	if usage.Attributed != wantUnit {
		t.Errorf("session attributed tokens = %+v, want %+v", usage.Attributed, wantUnit)
	}
	if usage.Requests != 2 {
		t.Errorf("session requests = %d, want 2", usage.Requests)
	}
	if unitTotal := addTokens(links[firstLink], links[secondLink]); unitTotal != wantUnit {
		t.Errorf("unit total = %+v, want %+v", unitTotal, wantUnit)
	}
}

// TestTelemetryAttributionRegisterRevokeAndRestart checks that requests written
// before an agent link are recalculated to it, that killing mid-recompute and
// restarting gives the same totals, and that revoking moves them back.
func TestTelemetryAttributionRegisterRevokeAndRestart(t *testing.T) {
	h := newAttributionHarness(t)
	defer stopHarnessWithClock(t, h)
	engineer := h.Session(attributionProject, "engineer-1")
	item := ledgerCreateItems(t, engineer, []map[string]any{
		{"kind": "unit", "title": "Backfilled attribution unit"},
	})[0]
	at := h.Clock().Now().Add(-time.Minute)
	tokens := telemetrysvc.Tokens{Input: 10, Output: 3, CacheRead: 4, CacheCreation: 2}
	const total = 1001
	exportLogRecords(t, engineer, apiRequestRecords(1, total, at, tokens, "a_history", "", "")...)
	flushTelemetryUntil(t, h, "requests before registration written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") == total
	})
	flushTelemetry(t, h)

	sid := sessionIDByName(t, h.DB(), "engineer-1")
	day := telemetryLocalDay(at)
	expected := scaleTokens(tokens, total)
	usage := querySessionUsage(t, h, []session.SessionID{session.SessionID(sid)}, day, day)[session.SessionID(sid)]
	if usage.Unattributed != expected || usage.Attributed != (telemetrysvc.Tokens{}) || usage.Requests != total {
		t.Fatalf("usage before registration = %+v, want unattributed %+v and %d requests", usage, expected, total)
	}
	if got := telemetryDailySplitRequestSum(t, h, int64(sid), day, "unattributed"); got != total {
		t.Fatalf("split unattributed request sum before registration = %d, want %d", got, total)
	}
	if got := telemetryDailySplitRequestSum(t, h, int64(sid), day, "link"); got != 0 {
		t.Fatalf("split link request sum before registration = %d, want 0", got)
	}

	linkID := ledgerLinkAgent(t, engineer, item, "agent", "a_history")
	h.Clock().Advance(5 * time.Second)
	h.WaitFor("first recompute batch", func() bool {
		return telemetryAttributedCount(t, h, "link", linkID) == 1000
	})
	if got := telemetryAttributedCount(t, h, "link", linkID); got != 1000 {
		t.Fatalf("linked requests after first batch = %d, want 1000", got)
	}
	if seq := telemetryStateLedgerSeq(t, h); seq >= ledgerLatestChangeSeq(t, h) {
		t.Fatalf("ledger_seq advanced to %d during partial recompute", seq)
	}

	h.Kill()
	h.Restart()
	advanceUntil(t, h, 5*time.Second, "attribution recompute after restart", func() bool {
		return telemetryAttributedCount(t, h, "link", linkID) == total &&
			queryLinkTokens(t, h, []ledger.LinkID{linkID})[linkID] == expected
	})
	h.Settle()
	if seq, latest := telemetryStateLedgerSeq(t, h), ledgerLatestChangeSeq(t, h); seq != latest {
		t.Fatalf("ledger_seq after restart = %d, want %d", seq, latest)
	}
	usage = querySessionUsage(t, h, []session.SessionID{session.SessionID(sid)}, day, day)[session.SessionID(sid)]
	if usage.Attributed != expected || usage.Unattributed != (telemetrysvc.Tokens{}) || usage.Requests != total {
		t.Errorf("usage after restart = %+v, want attributed %+v and %d requests", usage, expected, total)
	}
	if got := telemetryLinkTokenRequestSum(t, h, linkID, int64(sid), day); got != total {
		t.Errorf("link token request sum after restart = %d, want %d", got, total)
	}
	if got := telemetryDailySplitRequestSum(t, h, int64(sid), day, "link"); got != total {
		t.Errorf("split link request sum after restart = %d, want %d", got, total)
	}
	if got := telemetryDailySplitRequestSum(t, h, int64(sid), day, "unattributed"); got != 0 {
		t.Errorf("split unattributed request sum after restart = %d, want 0", got)
	}

	ledgerUnlinkAgent(t, engineer, linkID, "registered by mistake")
	advanceUntil(t, h, 5*time.Second, "attribution recompute after revocation", func() bool {
		current := querySessionUsage(t, h, []session.SessionID{session.SessionID(sid)}, day, day)[session.SessionID(sid)]
		return current.Attributed == (telemetrysvc.Tokens{}) &&
			current.Unattributed == expected &&
			telemetryAttributedCount(t, h, "unattributed", 0) == total
	})
	h.Settle()
	if seq, latest := telemetryStateLedgerSeq(t, h), ledgerLatestChangeSeq(t, h); seq != latest {
		t.Fatalf("ledger_seq after revocation = %d, want %d", seq, latest)
	}
	if got := queryLinkTokens(t, h, []ledger.LinkID{linkID})[linkID]; got != (telemetrysvc.Tokens{}) {
		t.Errorf("revoked link tokens = %+v, want zero", got)
	}
	usage = querySessionUsage(t, h, []session.SessionID{session.SessionID(sid)}, day, day)[session.SessionID(sid)]
	if usage.Attributed != (telemetrysvc.Tokens{}) || usage.Unattributed != expected || usage.Requests != total {
		t.Errorf("usage after revocation = %+v, want unattributed %+v and %d requests", usage, expected, total)
	}
	if got := telemetryLinkTokenRequestSum(t, h, linkID, int64(sid), day); got != 0 {
		t.Errorf("link token request sum after revocation = %d, want 0", got)
	}
	if got := telemetryDailySplitRequestSum(t, h, int64(sid), day, "link"); got != 0 {
		t.Errorf("split link request sum after revocation = %d, want 0", got)
	}
	if got := telemetryDailySplitRequestSum(t, h, int64(sid), day, "unattributed"); got != total {
		t.Errorf("split unattributed request sum after revocation = %d, want %d", got, total)
	}
}

// TestTelemetryAttributionAcrossRetention checks that expired and retained raw
// telemetry recalculate separately after retroactive linking and revocation,
// and that link totals stay equal to session usage by day.
func TestTelemetryAttributionAcrossRetention(t *testing.T) {
	h := newAttributionHarness(t)
	defer stopHarnessWithClock(t, h)
	engineer := h.Session(attributionProject, "engineer-history")
	sid := session.SessionID(sessionIDByName(t, h.DB(), "engineer-history"))
	units := ledgerCreateItems(t, engineer, []map[string]any{
		{"kind": "unit", "title": "History old unit"},
		{"kind": "unit", "title": "History new unit"},
	})
	unitOld, unitNew := units[0], units[1]
	workItem := ledgerCreateItems(t, engineer, []map[string]any{
		{"kind": "work-item", "title": "History work item", "parent": strconv.FormatInt(unitNew, 10)},
	})[0]
	linkOld := ledgerLinkAgent(t, engineer, unitOld, "workflow", "wf_history_old")
	flushTelemetry(t, h)

	oldAt := h.Clock().Now()
	oldLinked := telemetrysvc.Tokens{Input: 1000, Output: 100, CacheRead: 200, CacheCreation: 50}
	oldHistory := telemetrysvc.Tokens{Input: 300, Output: 30, CacheRead: 40, CacheCreation: 10}
	oldOverhead := telemetrysvc.Tokens{Input: 70, Output: 7, CacheRead: 8, CacheCreation: 1}
	exportLogRecords(t, engineer,
		apiRequestRecord(1, oldAt, oldLinked, "a_worker", "", "wf_history_old"),
		apiRequestRecord(2, oldAt, oldHistory, "a_history", "", ""),
		apiRequestRecord(3, oldAt, oldOverhead, "", "", ""),
	)
	flushTelemetryUntil(t, h, "old history requests written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") == 3
	})
	flushTelemetry(t, h)
	lastCleanupBefore := telemetryCleanupLastAt(t, h.DB())
	if got := telemetryRowCount(t, h.DB(), "telemetry_agents"); got != 2 {
		t.Fatalf("agents before cleanup = %d, want 2", got)
	}
	if runs := telemetryRowCount(t, h.DB(), "telemetry_runs"); runs == 0 {
		t.Fatal("no runs before cleanup")
	}
	if got := queryLinkTokens(t, h, []ledger.LinkID{linkOld})[linkOld]; got != oldLinked {
		t.Fatalf("old link tokens before cleanup = %+v, want %+v", got, oldLinked)
	}

	h.Stop()
	h.Clock().Advance(100 * 24 * time.Hour)
	h.Restart()
	h.Settle()
	cleanupDone := func() bool {
		return telemetryCleanupLastAt(t, h.DB()).After(lastCleanupBefore) &&
			telemetryRowCount(t, h.DB(), "telemetry_events") == 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_points") == 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_runs") == 0 &&
			telemetryRowCount(t, h.DB(), "telemetry_agents") == 0
	}
	cleanupDeadline := time.Now().Add(30 * time.Second)
	for !cleanupDone() {
		if time.Now().After(cleanupDeadline) {
			t.Fatalf("cleanup after 100 days did not finish: events %d points %d runs %d agents %d last cleanup %v want after %v",
				telemetryRowCount(t, h.DB(), "telemetry_events"),
				telemetryRowCount(t, h.DB(), "telemetry_points"),
				telemetryRowCount(t, h.DB(), "telemetry_runs"),
				telemetryRowCount(t, h.DB(), "telemetry_agents"),
				telemetryCleanupLastAt(t, h.DB()), lastCleanupBefore)
		}
		h.Clock().Advance(100 * time.Millisecond)
		h.Settle()
		time.Sleep(10 * time.Millisecond)
	}

	oldDay := telemetryLocalDay(oldAt)
	oldUsage := querySessionUsage(t, h, []session.SessionID{sid}, oldDay, oldDay)[sid]
	if oldUsage.Attributed != oldLinked || oldUsage.Unattributed != oldHistory ||
		oldUsage.Overhead != oldOverhead || oldUsage.Requests != 3 {
		t.Fatalf("old day usage after cleanup = %+v, want attributed %+v unattributed %+v overhead %+v requests 3",
			oldUsage, oldLinked, oldHistory, oldOverhead)
	}
	if got := queryLinkTokens(t, h, []ledger.LinkID{linkOld})[linkOld]; got != oldLinked {
		t.Fatalf("old link tokens after cleanup = %+v, want %+v", got, oldLinked)
	}

	engineerAfter := h.Session(attributionProject, "engineer-history")
	if got := sessionIDByName(t, h.DB(), "engineer-history"); got != int64(sid) {
		t.Fatalf("session ID after restart = %d, want %d", got, sid)
	}
	recentAt := h.Clock().Now().Add(-time.Minute)
	recentHistory := telemetrysvc.Tokens{Input: 500, Output: 50, CacheRead: 60, CacheCreation: 20}
	exportLogRecords(t, engineerAfter, apiRequestRecord(4, recentAt, recentHistory, "a_history", "", ""))
	flushTelemetryUntil(t, h, "recent history request written", func() bool {
		return telemetryRowCount(t, h.DB(), "telemetry_events") == 1
	})
	rows := telemetryAttributionRows(t, h, int64(sid))
	if len(rows) != 1 || rows[0].Attributed != "unattributed" || rows[0].LinkID != 0 {
		t.Fatalf("recent request attribution before linking = %+v, want unattributed", rows)
	}

	linkNew := ledgerLinkAgent(t, engineerAfter, workItem, "agent", "a_history")
	flushTelemetryUntil(t, h, "recent history request recalculated", func() bool {
		links := queryLinkTokens(t, h, []ledger.LinkID{linkOld, linkNew})
		return links[linkOld] == oldLinked &&
			links[linkNew] == recentHistory &&
			telemetryStateLedgerSeq(t, h) == ledgerLatestChangeSeq(t, h)
	})
	rows = telemetryAttributionRows(t, h, int64(sid))
	if len(rows) != 1 || rows[0].Attributed != "link" || rows[0].LinkID != linkNew {
		t.Fatalf("recent request attribution after linking = %+v, want link %d", rows, linkNew)
	}
	recentDay := telemetryLocalDay(recentAt)
	if oldDay == recentDay {
		t.Fatalf("old and recent days are both %s", oldDay)
	}
	links := queryLinkTokens(t, h, []ledger.LinkID{linkOld, linkNew})
	byDay := queryLinkTokensByDay(t, h, []ledger.LinkID{linkOld, linkNew}, oldDay, recentDay)
	if len(byDay) != 2 || byDay[oldDay] != oldLinked || byDay[recentDay] != recentHistory {
		t.Fatalf("link tokens by day = %+v, want %s=%+v and %s=%+v", byDay, oldDay, oldLinked, recentDay, recentHistory)
	}
	recentUsage := querySessionUsage(t, h, []session.SessionID{sid}, recentDay, recentDay)[sid]
	if recentUsage.Attributed != recentHistory || recentUsage.Unattributed != (telemetrysvc.Tokens{}) ||
		recentUsage.Overhead != (telemetrysvc.Tokens{}) || recentUsage.Requests != 1 {
		t.Fatalf("recent day usage = %+v, want attributed %+v and 1 request", recentUsage, recentHistory)
	}
	rangeUsage := querySessionUsage(t, h, []session.SessionID{sid}, oldDay, recentDay)[sid]
	wantTotal := addTokens(oldLinked, recentHistory)
	if rangeUsage.Attributed != wantTotal || rangeUsage.Unattributed != oldHistory ||
		rangeUsage.Overhead != oldOverhead || rangeUsage.Requests != 4 {
		t.Fatalf("range usage = %+v, want attributed %+v unattributed %+v overhead %+v requests 4",
			rangeUsage, wantTotal, oldHistory, oldOverhead)
	}
	if unitTotal := addTokens(links[linkOld], links[linkNew]); unitTotal != rangeUsage.Attributed ||
		addTokens(byDay[oldDay], byDay[recentDay]) != unitTotal {
		t.Fatalf("unit total = %+v, want session attributed %+v and by-day total %+v",
			unitTotal, rangeUsage.Attributed, addTokens(byDay[oldDay], byDay[recentDay]))
	}

	ledgerUnlinkAgent(t, engineerAfter, linkOld, "attribution on old unit removed")
	flushTelemetryUntil(t, h, "old unit link revoked", func() bool {
		return telemetryStateLedgerSeq(t, h) == ledgerLatestChangeSeq(t, h)
	})
	links = queryLinkTokens(t, h, []ledger.LinkID{linkOld, linkNew})
	if links[linkOld] != oldLinked || links[linkNew] != recentHistory {
		t.Errorf("link tokens after revocation = %+v, want %d=%+v and %d=%+v",
			links, linkOld, oldLinked, linkNew, recentHistory)
	}
	byDay = queryLinkTokensByDay(t, h, []ledger.LinkID{linkOld, linkNew}, oldDay, recentDay)
	if len(byDay) != 2 || byDay[oldDay] != oldLinked || byDay[recentDay] != recentHistory {
		t.Errorf("link tokens by day after revocation = %+v, want %s=%+v and %s=%+v",
			byDay, oldDay, oldLinked, recentDay, recentHistory)
	}
	rangeUsage = querySessionUsage(t, h, []session.SessionID{sid}, oldDay, recentDay)[sid]
	if rangeUsage.Attributed != wantTotal || rangeUsage.Unattributed != oldHistory ||
		rangeUsage.Overhead != oldOverhead || rangeUsage.Requests != 4 {
		t.Errorf("range usage after revocation = %+v, want attributed %+v unattributed %+v overhead %+v requests 4",
			rangeUsage, wantTotal, oldHistory, oldOverhead)
	}
	if unitTotal := addTokens(links[linkOld], links[linkNew]); unitTotal != wantTotal ||
		unitTotal != rangeUsage.Attributed || unitTotal != addTokens(byDay[oldDay], byDay[recentDay]) {
		t.Errorf("unit total after revocation = %+v, want %+v and matching session by-day attributed tokens", unitTotal, wantTotal)
	}
}
