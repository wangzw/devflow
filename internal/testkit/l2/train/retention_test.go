package train

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainapi "github.com/wangzw/devflow/internal/train"
)

// l2RetCleanupInterval is distinct from the harness poll interval and request
// timeouts so exact timer counts identify the cleanup timer.
const l2RetCleanupInterval = 90 * time.Second

type l2RetEventRow struct {
	ID   int64  `gorm:"column:id"`
	Type string `gorm:"column:type"`
}

func l2RetQueryCount(h *testkit.Harness, query string, args ...any) (int64, error) {
	var count int64
	err := h.DB().Raw(query, args...).Row().Scan(&count)
	return count, err
}

func l2RetCount(t *testing.T, h *testkit.Harness, query string, args ...any) int64 {
	t.Helper()
	count, err := l2RetQueryCount(h, query, args...)
	if err != nil {
		t.Fatalf("count query %q args %v: %v", query, args, err)
	}
	return count
}

// l2RetEventsAfter reads the internal train_events sequence through read-only
// SQL. It verifies the retention storage contract and event sequence; it is
// not a session wait or a public event read path. Notification waits use
// notify.events and public event content is read through observe.changes.
func l2RetEventsAfter(t *testing.T, h *testkit.Harness, afterID int64) []l2RetEventRow {
	t.Helper()
	var rows []l2RetEventRow
	if err := h.DB().Raw("SELECT id, type FROM train_events WHERE id > ? ORDER BY id", afterID).Scan(&rows).Error; err != nil {
		t.Fatalf("querying events after %d: %v", afterID, err)
	}
	return rows
}

func l2RetRequireTypes(t *testing.T, rows []l2RetEventRow, want ...string) {
	t.Helper()
	if len(rows) != len(want) {
		t.Fatalf("events = %+v, want types %v", rows, want)
	}
	for i, row := range rows {
		if row.Type != want[i] {
			t.Fatalf("event %d type = %q, want %q; events=%+v", i, row.Type, want[i], rows)
		}
		if i > 0 && row.ID <= rows[i-1].ID {
			t.Fatalf("event ids not strictly increasing: %+v", rows)
		}
	}
}

func l2RetAssertCursorExpired(t *testing.T, h *testkit.Harness, target string, cursor int64) {
	t.Helper()
	response := l2TrainObserveChangesRaw(t, h, l2TrainProject, target, cursor)
	response.RequireAppError(t, http.StatusGone, apperr.CursorExpired)
}

func l2RetObserveChangesPage(t *testing.T, h *testkit.Harness, target string, cursor int64) l2TrainObserveChangePage {
	t.Helper()
	return l2TrainObserveChangesPage(t, h, l2TrainProject, target, cursor)
}

func l2RetRequireEventPage(t *testing.T, page l2TrainObserveChangePage, wantCursor, wantNext int64, want []l2RetEventRow) {
	t.Helper()
	if len(page.Events) != len(want) || page.Cursor != wantCursor || page.NextCursor != wantNext || page.HasMore {
		t.Fatalf("observe.changes page at %d = len %d cursor %d next %d has_more %t, want %d/%d/%d/false",
			wantCursor, len(page.Events), page.Cursor, page.NextCursor, page.HasMore, len(want), wantCursor, wantNext)
	}
	for i, change := range page.Events {
		if change.Cursor != want[i].ID || change.Type != want[i].Type {
			t.Fatalf("observe.changes event %d = %d/%s, want %d/%s", i, change.Cursor, change.Type, want[i].ID, want[i].Type)
		}
	}
}

func l2RetTrainReport(t *testing.T, h *testkit.Harness, target, since string) trainapi.ReportResponse {
	t.Helper()
	path := l2TrainTargetPath(target, "/report")
	if since != "" {
		query := url.Values{}
		query.Set("since", since)
		path += "?" + query.Encode()
	}
	res := l2TrainDo(t, h, http.MethodGet, path, "")
	if res.status != http.StatusOK {
		t.Fatalf("GET train.report status = %d, body=%s", res.status, res.body)
	}
	var report trainapi.ReportResponse
	if err := json.Unmarshal(res.body, &report); err != nil {
		t.Fatalf("decoding train.report response %s: %v", res.body, err)
	}
	return report
}

func l2RetWaitCleanupTimer(t *testing.T, h *testkit.Harness, what string) {
	t.Helper()
	h.WaitFor(what, func() bool {
		deadline := h.Clock().Now().Add(l2RetCleanupInterval)
		return h.Clock().WaitersFor(l2RetCleanupInterval) == 1 &&
			h.Clock().WaitersAt(deadline) == 1
	})
}

func l2RetAdvanceCleanup(t *testing.T, h *testkit.Harness, d time.Duration) {
	t.Helper()
	h.WaitTrainIdle()
	l2RetWaitCleanupTimer(t, h, "train cleanup timer armed")
	h.Clock().Advance(d)
	l2RetWaitCleanupTimer(t, h, "train cleanup timer re-armed")
	h.WaitTrainIdle()
}

func l2RetResume(t *testing.T, h *testkit.Harness, target string) {
	t.Helper()
	l2TrainPostOK(t, h, http.MethodPost, l2TrainTargetPath(target, "/resume"), map[string]any{
		"requested_by": "ops",
	})
}

// l2RetCreateCheckingSegment creates a segment without registering an observer
// session. Retention checks public segment state, observe.changes event
// content and internal rows; it does not wait for train notifications.
func l2RetCreateCheckingSegment(t *testing.T, h *testkit.Harness, target, branch, base, tag string) (int64, string, int) {
	t.Helper()
	head := l2TrainCreateBranch(t, h, branch, base, map[string]string{"src/" + tag + ".txt": tag + "\n"})
	status, document, body := l2TrainDoJSON(t, h, http.MethodPost, "/api/v1/trains/submit", map[string]any{
		"target":       target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          tag,
		"requested_by": "session-a",
	})
	if status != http.StatusOK {
		t.Fatalf("POST train.submit(%s) status = %d, body=%s", branch, status, body)
	}
	id := l2TrainRequireIntField(t, document, "segment_id")
	l2TrainSync(t, h, target)
	l2TrainWaitCheckingWithPR(t, h, target, id)
	view := l2TrainGetStatus(t, h, target)
	segment := l2TrainFindSegment(t, view, id)
	if segment.State != "checking" || segment.CheckPR == nil {
		t.Fatalf("segment %d = state %q check_pr %v, want checking with check_pr", id, segment.State, segment.CheckPR)
	}
	return id, head, *segment.CheckPR
}

func l2RetFailSegment(t *testing.T, h *testkit.Harness, target string, id int64, head string, pr int, runID, checkID, jobID, suiteID int64, logText string) {
	t.Helper()
	l2TrainScriptFailedRun(t, h, head, pr, runID, checkID, jobID, suiteID, logText)
	l2TrainSync(t, h, target)
	l2TrainWaitSegmentState(t, h, id, "failed")
}

// TestRetention checks retention cleanup deletions, retained active records,
// internal event sequence and cursor bookkeeping, observe.changes cursor
// expiry and event content, train.segment state, train.report contents and
// event id growth. Read-only SQL against train_events, train_runs,
// train_check_runs, train_failures, train_actions and train_targets verifies
// the internal retention storage contract; it is not a session wait. Public
// state comes from train.segment and train.status and event content is read
// through observe.changes. The full observe.changes and observe.report
// contracts are owned by the observe suite in unit 3.10.
func TestRetention(t *testing.T) {
	const retention = 45 * 24 * time.Hour
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.train = func(c *trainapi.Config) {
			c.FailureTimeout = 7200 * time.Hour
			c.HistoryRetention = retention
			c.EventRetention = retention
			c.CleanupInterval = l2RetCleanupInterval
		}
	})
	base := l2TrainPrepareTarget(t, h, "main")

	for i := 0; i < 501; i++ {
		l2TrainPause(t, h, "main", "retention")
		l2RetResume(t, h, "main")
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_events"); count <= 1000 {
		t.Fatalf("seeded events = %d, want more than 1000 to exercise cleanup batching", count)
	}

	idL, headL, prL := l2RetCreateCheckingSegment(t, h, "main", "train/main/ret-old-landed", base, "old-landed")
	l2RetFailSegment(t, h, "main", idL, headL, prL, 2101, 2102, 2103, 2104, "--- FAIL: TestOldLanded\n")
	l2TrainPostOK(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/accept", idL), map[string]any{
		"reason": "old accepted failure", "requested_by": "ops",
	})
	l2TrainSeedTargetSuccess(t, h, headL, 2105, 2106)
	branchL := "train/main/ret-old-landed"
	h.GitHub().Inject(fakegithub.Fault{
		Endpoint: fmt.Sprintf("DELETE /repos/example/project/git/refs/heads/%s", branchL),
		Status:   http.StatusUnauthorized,
		Times:    1,
	})
	l2TrainSync(t, h, "main")
	if state := l2TrainGetSegment(t, h, idL).State; state != "landed" {
		t.Fatalf("old landed segment state = %q, want landed", state)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE kind = ? AND status = ? AND intent LIKE ?", "delete_branch", "failed", "%"+branchL+"%"); count != 1 {
		t.Fatalf("old failed delete_branch actions = %d, want 1", count)
	}

	idV, headV, prV := l2RetCreateCheckingSegment(t, h, "main", "train/main/ret-old-voided", headL, "old-voided")
	l2RetFailSegment(t, h, "main", idV, headV, prV, 2111, 2112, 2113, 2114, "--- FAIL: TestOldVoided\n")
	cancelView := l2TrainPostOK(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", idV), map[string]any{
		"reason": "old cancel", "requested_by": "ops",
	})
	if got := l2TrainStringField(t, cancelView, "next_base"); got != headL {
		t.Fatalf("cancel next_base = %q, want %s", got, headL)
	}
	h.WaitTrainIdle()
	if state := l2TrainGetSegment(t, h, idV).State; state != "voided" {
		t.Fatalf("old voided segment state = %q, want voided", state)
	}

	// Read-only SQL verifies internal retention row counts, event sequence and
	// last_cursor bookkeeping, which are the internal storage contract.
	oldEvents := l2RetCount(t, h, "SELECT COUNT(*) FROM train_events")
	oldCursor := l2TrainDBInt(t, h, "SELECT COALESCE(MAX(id), 0) FROM train_events")
	if oldEvents <= 1000 || oldCursor <= 1000 {
		t.Fatalf("old events count=%d max id=%d, want more than 1000", oldEvents, oldCursor)
	}
	if got := l2TrainDBInt(t, h, "SELECT last_cursor FROM train_targets WHERE target = ?", "main"); got != oldCursor {
		t.Fatalf("target last_cursor before cleanup = %d, want %d", got, oldCursor)
	}
	l2RetRequireEventPage(t, l2RetObserveChangesPage(t, h, "main", oldCursor), oldCursor, oldCursor, nil)
	oldMaxActionID := l2TrainDBInt(t, h, "SELECT COALESCE(MAX(id), 0) FROM train_actions")
	if oldMaxActionID == 0 {
		t.Fatal("old actions were not recorded")
	}
	if pending := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE status = ?", "pending"); pending != 0 {
		t.Fatalf("old pending actions = %d, want 0", pending)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_runs WHERE segment_id IN (?, ?)", idL, idV); count != 2 {
		t.Fatalf("old runs = %d, want 2", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_check_runs WHERE segment_id IN (?, ?)", idL, idV); count != 2 {
		t.Fatalf("old check_runs = %d, want 2", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_failures WHERE segment_id IN (?, ?)", idL, idV); count != 2 {
		t.Fatalf("old failures = %d, want 2", count)
	}

	l2RetAdvanceCleanup(t, h, 20*24*time.Hour)
	midLandedAt := h.Clock().Now().UTC()
	idM, headM, prM := l2RetCreateCheckingSegment(t, h, "main", "train/main/ret-mid", headL, "mid")
	l2TrainScriptPassedRun(t, h, headM, prM, 2121, 2122, 2123)
	l2TrainSync(t, h, "main")
	if state := l2TrainGetSegment(t, h, idM).State; state != "landed" {
		t.Fatalf("mid segment state = %q, want landed", state)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ?", idM); count != 1 {
		t.Fatalf("mid runs = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?", idM); count != 1 {
		t.Fatalf("mid check_runs = %d, want 1", count)
	}
	midEvents := l2RetEventsAfter(t, h, oldCursor)
	l2RetRequireTypes(t, midEvents, "segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed")
	for _, event := range midEvents {
		if event.ID <= oldCursor {
			t.Fatalf("mid event id %d did not grow past old cursor %d", event.ID, oldCursor)
		}
	}
	lastMid := midEvents[len(midEvents)-1].ID
	if got := l2TrainDBInt(t, h, "SELECT last_cursor FROM train_targets WHERE target = ?", "main"); got != lastMid {
		t.Fatalf("target last_cursor after mid = %d, want %d", got, lastMid)
	}
	var midActionIDs []int64
	if err := h.DB().Raw("SELECT id FROM train_actions WHERE id > ? ORDER BY id", oldMaxActionID).Scan(&midActionIDs).Error; err != nil {
		t.Fatalf("listing mid actions: %v", err)
	}
	if len(midActionIDs) == 0 {
		t.Fatal("mid segment recorded no actions")
	}
	maxMidActionID := midActionIDs[len(midActionIDs)-1]

	l2RetAdvanceCleanup(t, h, 27*24*time.Hour)

	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_runs WHERE segment_id IN (?, ?)", idL, idV); count != 0 {
		t.Fatalf("old runs retained: %d", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_check_runs WHERE segment_id IN (?, ?)", idL, idV); count != 0 {
		t.Fatalf("old check_runs retained: %d", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_failures WHERE segment_id IN (?, ?)", idL, idV); count != 0 {
		t.Fatalf("old failures retained: %d", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE id <= ?", oldMaxActionID); count != 0 {
		t.Fatalf("old actions retained: %d", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_events WHERE id <= ?", oldCursor); count != 0 {
		t.Fatalf("old events retained: %d", count)
	}
	if state := l2TrainGetSegment(t, h, idM).State; state != "landed" {
		t.Fatalf("mid segment state after cleanup = %q, want landed", state)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ?", idM); count != 1 {
		t.Fatalf("mid runs after cleanup = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?", idM); count != 1 {
		t.Fatalf("mid check_runs after cleanup = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE id > ?", oldMaxActionID); count != int64(len(midActionIDs)) {
		t.Fatalf("actions after cleanup = %d, want %d mid actions", count, len(midActionIDs))
	}

	retainedEvents := l2RetEventsAfter(t, h, oldCursor)
	l2RetRequireTypes(t, retainedEvents, "segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed")
	minRetained := retainedEvents[0].ID
	oldestSupported := minRetained - 1
	if minRetained <= oldCursor {
		t.Fatalf("retained first event id = %d, want greater than old cursor %d", minRetained, oldCursor)
	}
	if got := l2TrainDBInt(t, h, "SELECT last_cursor FROM train_targets WHERE target = ?", "main"); got != lastMid {
		t.Fatalf("target last_cursor after cleanup = %d, want %d", got, lastMid)
	}
	if got := l2TrainDBInt(t, h, "SELECT cleaned_event_id FROM train_targets WHERE target = ?", "main"); got != oldestSupported {
		t.Fatalf("target cleaned_event_id after cleanup = %d, want %d", got, oldestSupported)
	}

	for _, cursor := range []int64{0, oldCursor - 1} {
		l2RetAssertCursorExpired(t, h, "main", cursor)
	}
	l2RetRequireEventPage(t, l2RetObserveChangesPage(t, h, "main", oldestSupported), oldestSupported, lastMid, retainedEvents)
	l2RetRequireEventPage(t, l2RetObserveChangesPage(t, h, "main", lastMid), lastMid, lastMid, nil)

	report := l2RetTrainReport(t, h, "main", "")
	if report.Target != "main" || len(report.Landed) != 1 {
		t.Fatalf("train.report after cleanup = %+v, want one landed segment", report)
	}
	landed := report.Landed[0]
	if landed.SegmentID != idM || landed.Base != headL || landed.Head != headM || landed.DurationSeconds != 0 || !landed.LandedAt.Equal(midLandedAt) {
		t.Fatalf("report landed entry = %+v, want segment %d base %s head %s at %s", landed, idM, headL, headM, midLandedAt)
	}
	if len(report.Voided) != 0 {
		t.Fatalf("report voided = %d, want 0", len(report.Voided))
	}
	if report.Checks.Runs != 1 || report.Checks.Passed != 1 || report.Checks.Failed != 0 || report.Checks.MedianRunSeconds != 0 {
		t.Fatalf("report checks = %+v, want runs=1 passed=1 failed=0 median=0", report.Checks)
	}
	if report.Rates.FirstPassDenominator != 1 || report.Rates.FirstPassNumerator != 1 || report.Rates.MedianTimeToLandSeconds != 0 {
		t.Fatalf("report rates = %+v, want first pass 1/1 with zero median", report.Rates)
	}
	if report.Rates.FirstPass == nil || *report.Rates.FirstPass != 1 {
		t.Fatalf("report first_pass = %v, want 1", report.Rates.FirstPass)
	}
	if report.Retries != 0 || report.UrgentInserts != 0 || report.HasMore.Landed || report.HasMore.Voided || report.HasMore.Breakages {
		t.Fatalf("report counters/has_more = retries %d urgent %d has_more %+v", report.Retries, report.UrgentInserts, report.HasMore)
	}

	idO, headO, prO := l2RetCreateCheckingSegment(t, h, "main", "train/main/ret-open", headM, "open")
	l2RetFailSegment(t, h, "main", idO, headO, prO, 2131, 2132, 2133, 2134, "--- FAIL: TestOpen\n")
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ?", idO); count != 1 {
		t.Fatalf("open runs = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?", idO); count != 1 {
		t.Fatalf("open check_runs = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_failures WHERE segment_id = ?", idO); count != 1 {
		t.Fatalf("open failures = %d, want 1", count)
	}
	h.GitHub().Inject(fakegithub.Fault{
		Endpoint: "POST /repos/example/project/actions/runs/2131/rerun-failed-jobs",
		Status:   http.StatusUnprocessableEntity,
		Body:     `{"message":"retry temporarily unavailable"}`,
		Times:    10,
	})
	retryResponse := l2TrainPostOK(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/retry", idO), map[string]any{
		"requested_by": "ops",
	})
	if state := l2TrainStringField(t, retryResponse, "state"); state != "checking" {
		t.Fatalf("retry state = %q, want checking", state)
	}
	h.WaitTrainIdle()
	pendingActionID := l2TrainDBInt(t, h, "SELECT COALESCE(MIN(id), 0) FROM train_actions WHERE kind = ? AND status = ?", "rerun_failed_jobs", "pending")
	if pendingActionID == 0 {
		t.Fatal("retry did not leave a pending rerun_failed_jobs action")
	}
	var openActionIDs []int64
	if err := h.DB().Raw("SELECT id FROM train_actions WHERE id > ? ORDER BY id", maxMidActionID).Scan(&openActionIDs).Error; err != nil {
		t.Fatalf("listing open actions: %v", err)
	}
	foundPending := false
	for _, id := range openActionIDs {
		if id == pendingActionID {
			foundPending = true
		}
	}
	if !foundPending {
		t.Fatalf("pending action %d not in open actions %v", pendingActionID, openActionIDs)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE id > ? AND status = ?", maxMidActionID, "done"); count != 1 {
		t.Fatalf("open done actions = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE id > ? AND status = ?", maxMidActionID, "pending"); count != 1 {
		t.Fatalf("open pending actions = %d, want 1", count)
	}

	openEvents := l2RetEventsAfter(t, h, lastMid)
	l2RetRequireTypes(t, openEvents, "segment_accepted", "run_started", "run_finished", "segment_failed", "segment_retry_requested")
	for _, event := range openEvents {
		if event.ID <= lastMid {
			t.Fatalf("open event id %d did not grow past previous cursor %d", event.ID, lastMid)
		}
	}
	lastOpen := openEvents[len(openEvents)-1].ID
	if got := l2TrainDBInt(t, h, "SELECT last_cursor FROM train_targets WHERE target = ?", "main"); got != lastOpen {
		t.Fatalf("target last_cursor after open retry = %d, want %d", got, lastOpen)
	}
	openMin := openEvents[0].ID

	l2RetAdvanceCleanup(t, h, 20*24*time.Hour)

	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ?", idM); count != 0 {
		t.Fatalf("mid runs retained after aging: %d", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?", idM); count != 0 {
		t.Fatalf("mid check_runs retained after aging: %d", count)
	}
	for _, id := range midActionIDs {
		if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE id = ?", id); count != 0 {
			t.Fatalf("mid action %d retained after aging: %d", id, count)
		}
	}
	for _, id := range openActionIDs {
		if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE id = ?", id); count != 1 {
			t.Fatalf("open action %d after mid cleanup = %d, want 1", id, count)
		}
	}
	if state := l2TrainGetSegment(t, h, idO).State; state != "checking" {
		t.Fatalf("open segment state = %q, want checking", state)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ?", idO); count != 1 {
		t.Fatalf("open runs after cleanup = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?", idO); count != 1 {
		t.Fatalf("open check_runs after cleanup = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_failures WHERE segment_id = ?", idO); count != 1 {
		t.Fatalf("open failures after cleanup = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE id = ? AND status = ?", pendingActionID, "pending"); count != 1 {
		t.Fatalf("pending action retained = %d, want 1", count)
	}
	finalOpenEvents := l2RetEventsAfter(t, h, lastMid)
	l2RetRequireTypes(t, finalOpenEvents, "segment_accepted", "run_started", "run_finished", "segment_failed", "segment_retry_requested")
	if finalOpenEvents[0].ID != openMin {
		t.Fatalf("open events ids changed: got %d, want %d", finalOpenEvents[0].ID, openMin)
	}
	l2RetRequireEventPage(t, l2RetObserveChangesPage(t, h, "main", lastMid), lastMid, lastOpen, finalOpenEvents)
	if got := l2TrainDBInt(t, h, "SELECT last_cursor FROM train_targets WHERE target = ?", "main"); got != lastOpen {
		t.Fatalf("target last_cursor after mid cleanup = %d, want %d", got, lastOpen)
	}

	l2RetAdvanceCleanup(t, h, 27*24*time.Hour)
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_events"); count != 0 {
		t.Fatalf("events after full aging = %d, want 0", count)
	}

	if state := l2TrainGetSegment(t, h, idO).State; state != "checking" {
		t.Fatalf("open segment state after full aging = %q, want checking", state)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ?", idO); count != 1 {
		t.Fatalf("old open runs retained = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?", idO); count != 1 {
		t.Fatalf("old open check_runs retained = %d, want 1", count)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_failures WHERE segment_id = ?", idO); count != 1 {
		t.Fatalf("old open failures retained = %d, want 1", count)
	}
	if remaining := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE status IN (?, ?)", "done", "failed"); remaining != 0 {
		t.Fatalf("completed actions after full aging = %d, want 0", remaining)
	}
	if count := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions WHERE id = ? AND status = ?", pendingActionID, "pending"); count != 1 {
		t.Fatalf("pending action after full aging = %d, want 1", count)
	}
	if total := l2RetCount(t, h, "SELECT COUNT(*) FROM train_actions"); total != 1 {
		t.Fatalf("actions after full aging = %d, want only the pending action", total)
	}
	if got := l2TrainDBInt(t, h, "SELECT last_cursor FROM train_targets WHERE target = ?", "main"); got != lastOpen {
		t.Fatalf("target last_cursor after event cleanup = %d, want unchanged %d", got, lastOpen)
	}
	if got := l2TrainDBInt(t, h, "SELECT cleaned_event_id FROM train_targets WHERE target = ?", "main"); got != lastOpen {
		t.Fatalf("target cleaned_event_id after event cleanup = %d, want %d", got, lastOpen)
	}
	for _, cursor := range []int64{0, lastOpen - 1} {
		l2RetAssertCursorExpired(t, h, "main", cursor)
	}
	l2RetRequireEventPage(t, l2RetObserveChangesPage(t, h, "main", lastOpen), lastOpen, lastOpen, nil)

	l2TrainPause(t, h, "main", "after cleanup")
	l2RetResume(t, h, "main")
	newEvents := l2RetEventsAfter(t, h, lastOpen)
	l2RetRequireTypes(t, newEvents, "target_paused", "target_resumed")
	for _, event := range newEvents {
		if event.ID <= lastOpen {
			t.Fatalf("new event id %d did not grow past last cursor %d", event.ID, lastOpen)
		}
	}
	newCursor := newEvents[len(newEvents)-1].ID
	if got := l2TrainDBInt(t, h, "SELECT last_cursor FROM train_targets WHERE target = ?", "main"); got != newCursor || got <= lastOpen {
		t.Fatalf("target last_cursor after new events = %d, want %d (> %d)", got, newCursor, lastOpen)
	}
	if got := l2TrainDBInt(t, h, "SELECT cleaned_event_id FROM train_targets WHERE target = ?", "main"); got != lastOpen {
		t.Fatalf("target cleaned_event_id after new events = %d, want unchanged %d", got, lastOpen)
	}
	l2RetRequireEventPage(t, l2RetObserveChangesPage(t, h, "main", lastOpen), lastOpen, newCursor, newEvents)
}
