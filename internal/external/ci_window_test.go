package external

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func newCIWindowHarness(t *testing.T, keys map[string]string, seed ciPositionSeed) *ciHarness {
	t.Helper()
	h := newCIHarness(t)
	if err := h.m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("authenticate fake GitHub: %v", err)
	}
	seedCIHistoryPosition(t, h.m.db, h.id, keys, seed)
	return h
}

func applyCIHistoryStep4(t *testing.T, h *ciHarness, result ciStep4Result, consumed map[int64]struct{}) {
	t.Helper()
	snapshotWrite(t, h.m, h.id, func(w *snapshotWriter) error {
		return result.apply(w, consumed)
	})
}

func ciConsumedAll(runs []ciRun) map[int64]struct{} {
	out := make(map[int64]struct{}, len(runs))
	for _, run := range runs {
		out[run.ID] = struct{}{}
	}
	return out
}

func ciWindowListQueries(t *testing.T, h *ciHarness) []url.Values {
	t.Helper()
	requests := h.gh.Requests()
	out := make([]url.Values, 0, len(requests))
	for _, req := range requests {
		if req.Path != "/repos/"+h.project+"/actions/runs" {
			t.Errorf("request path = %q, want actions runs list", req.Path)
			continue
		}
		values, err := url.ParseQuery(req.Query)
		if err != nil {
			t.Fatalf("parse query %q: %v", req.Query, err)
		}
		out = append(out, values)
	}
	return out
}

func ciWindowAssertListQuery(t *testing.T, values url.Values, page int, created string) {
	t.Helper()
	if got := values.Get("branch"); got != "main" {
		t.Errorf("query branch = %q, want main", got)
	}
	if got := values.Get("event"); got != "push" {
		t.Errorf("query event = %q, want push", got)
	}
	if got := values.Get("created"); got != created {
		t.Errorf("query created = %q, want %q", got, created)
	}
	if got := values.Get("per_page"); got != "100" {
		t.Errorf("query per_page = %q, want 100", got)
	}
	if got := values.Get("page"); got != fmt.Sprintf("%d", page) {
		t.Errorf("query page = %q, want %d", got, page)
	}
	if _, ok := values["status"]; ok {
		t.Errorf("query contains status: %v", values)
	}
	if _, ok := values["head_sha"]; ok {
		t.Errorf("query contains head_sha: %v", values)
	}
	for key := range values {
		switch key {
		case "branch", "created", "event", "page", "per_page":
		default:
			t.Errorf("unexpected query parameter %q in %v", key, values)
		}
	}
}

func TestCIHistoryWindowBisection(t *testing.T) {
	t.Parallel()

	t.Run("bisects backlog and advances past an in-progress run", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := ciAt(0)
		roundStart := ciAt(2000)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
		}, ciPositionSeed{})
		h.clock.Advance(roundStart.Sub(h.clock.Now()))

		runs := make([]fakegithub.WorkflowRun, 0, 1400)
		runs = append(runs, ciFakeRun(10000, "test", "main", "c-run", "in_progress", "", 1,
			ciAt(1), ciAt(1), ciAt(2), ciRunURL(h.project, 10000)))
		for i := 2; i <= 1401; i++ {
			created := ciAt(i)
			runs = append(runs, ciFakeRun(int64(i), "test", "main", fmt.Sprintf("c%d", i),
				"completed", "success", 1, created, created.Add(time.Second),
				created.Add(2*time.Second), ciRunURL(h.project, int64(i))))
		}
		h.gh.SetWorkflowRuns(h.project, runs...)

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		first, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4 first round: %v", err)
		}
		if first.Outcome.Kind != ciWindowShrunk || !first.Outcome.NextEnd.Equal(ciAt(500)) {
			t.Fatalf("first outcome = %+v, want shrunk to %v", first.Outcome, ciAt(500))
		}
		if len(first.Runs) != 0 || len(first.Tracked) != 0 || len(first.Pending) != 0 {
			t.Errorf("first result = runs %d tracked %d pending %d, want none", len(first.Runs), len(first.Tracked), len(first.Pending))
		}
		if budget.list != 10 || len(h.gh.Requests()) != 10 {
			t.Errorf("first requests = budget %d recorded %d, want 10", budget.list, len(h.gh.Requests()))
		}
		queries := ciWindowListQueries(t, h)
		if len(queries) != 10 {
			t.Fatalf("first queries = %v, want ten", queries)
		}
		ciWindowAssertListQuery(t, queries[0], 1, ciWindowCreatedRange(since, roundStart))
		for page := 1; page <= 9; page++ {
			ciWindowAssertListQuery(t, queries[page], page, ciWindowCreatedRange(since, ciAt(1000)))
		}

		applyCIHistoryStep4(t, h, first, nil)
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(since) || keys[ciWindowKey] != timeText(ciAt(500)) {
			t.Errorf("positions after first round = %v, want since %q window %q",
				keys, timeText(since), timeText(ciAt(500)))
		}

		in = ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget = newCIFetchBudget(h.m)
		second, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4 second round: %v", err)
		}
		if second.Outcome.Kind != ciWindowFullyRead || !second.Outcome.End.Equal(ciAt(500)) {
			t.Fatalf("second outcome = %+v, want fully read at %v", second.Outcome, ciAt(500))
		}
		if len(second.Runs) != 500 || len(second.Pending) != 499 || len(second.Tracked) != 1 {
			t.Fatalf("second result = runs %d pending %d tracked %d, want 500 499 1",
				len(second.Runs), len(second.Pending), len(second.Tracked))
		}
		tracked := second.Tracked[0]
		if tracked.Run != 10000 || tracked.Commit != "c-run" || !tracked.CreatedAt.Equal(ciAt(1)) ||
			!tracked.LastReadAt.IsZero() || !tracked.TrackedAt.Equal(h.clock.Now()) {
			t.Errorf("tracked row = %+v, want in-progress run 10000", tracked)
		}
		if budget.list != 5 {
			t.Errorf("second budget list = %d, want 5 pages", budget.list)
		}
		applyCIHistoryStep4(t, h, second, ciConsumedAll(second.Pending))
		_, keys = loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(ciAt(500)) {
			t.Errorf("since after second round = %q, want %q", keys[ciSinceKey], timeText(ciAt(500)))
		}
		if _, ok := keys[ciWindowKey]; ok {
			t.Errorf("window after second round = %q, want cleared", keys[ciWindowKey])
		}
		ciHistoryRead(t, h.m, func(tx *gorm.DB) error {
			row, ok, loadErr := loadCITrackedRun(tx, h.id, 10000)
			if loadErr != nil {
				return loadErr
			}
			if !ok || row.Commit != "c-run" || !row.LastReadAt.IsZero() {
				t.Errorf("stored tracked run = %+v ok %v", row, ok)
			}
			return nil
		})

		in = ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget = newCIFetchBudget(h.m)
		third, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4 third round: %v", err)
		}
		if third.Outcome.Kind != ciWindowFullyRead || !third.Outcome.End.Equal(roundStart) {
			t.Fatalf("third outcome = %+v, want fully read at round start", third.Outcome)
		}
		if len(third.Runs) != 902 || len(third.Tracked) != 0 || len(third.Pending) != 902 {
			t.Fatalf("third result = runs %d tracked %d pending %d, want 902 0 902",
				len(third.Runs), len(third.Tracked), len(third.Pending))
		}
		if budget.list != 10 {
			t.Errorf("third budget list = %d, want 10 pages", budget.list)
		}
		applyCIHistoryStep4(t, h, third, ciConsumedAll(third.Pending))
		_, keys = loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(roundStart.Add(-ciPositionOverlap)) {
			t.Errorf("since after final round = %q, want %q", keys[ciSinceKey], timeText(roundStart.Add(-ciPositionOverlap)))
		}
		if _, ok := keys[ciWindowKey]; ok {
			t.Errorf("window after final round = %q, want cleared", keys[ciWindowKey])
		}
		parsedSince, err := parseTimeText(keys[ciSinceKey])
		if err != nil {
			t.Fatalf("parse final since: %v", err)
		}
		if !parsedSince.After(ciAt(1)) {
			t.Errorf("final since = %v, want after in-progress run creation %v", parsedSince, ciAt(1))
		}
		ids := ciHistoryTrackedIDs(t, h.m, h.id)
		if !slices.Equal(ids, []int64{10000}) {
			t.Errorf("tracked = %v, want only run 10000", ids)
		}
	})
}

func TestCIHistoryPagination(t *testing.T) {
	t.Parallel()

	t.Run("250 runs in one second read across three pages", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := ciAt(0)
		window := ciAt(1)
		roundStart := ciAt(100)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciWindowKey:   timeText(window),
		}, ciPositionSeed{})
		h.clock.Advance(roundStart.Sub(h.clock.Now()))
		runs := make([]fakegithub.WorkflowRun, 0, 250)
		for i := 1; i <= 250; i++ {
			runs = append(runs, ciFakeRun(int64(i), "test", "main", fmt.Sprintf("c%d", i),
				"completed", "success", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, int64(i))))
		}
		h.gh.SetWorkflowRuns(h.project, runs...)

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4: %v", err)
		}
		if result.Outcome.Kind != ciWindowFullyRead || !result.Outcome.End.Equal(window) {
			t.Fatalf("outcome = %+v, want fully read at %v", result.Outcome, window)
		}
		if len(result.Runs) != 250 || len(result.Pending) != 250 || len(result.Tracked) != 0 {
			t.Fatalf("result = runs %d pending %d tracked %d, want 250 250 0",
				len(result.Runs), len(result.Pending), len(result.Tracked))
		}
		if budget.list != 3 {
			t.Errorf("budget list = %d, want 3", budget.list)
		}
		queries := ciWindowListQueries(t, h)
		if len(queries) != 3 {
			t.Fatalf("queries = %d, want 3", len(queries))
		}
		created := ciWindowCreatedRange(since, window)
		for i, values := range queries {
			ciWindowAssertListQuery(t, values, i+1, created)
		}

		applyCIHistoryStep4(t, h, result, ciConsumedAll(result.Pending))
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(window) {
			t.Errorf("since = %q, want %q", keys[ciSinceKey], timeText(window))
		}
		if _, ok := keys[ciWindowKey]; ok {
			t.Errorf("window = %q, want cleared", keys[ciWindowKey])
		}
	})

	t.Run("1200 runs in one second use the first 1000 and clear the window", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := ciAt(0)
		window := ciAt(1)
		roundStart := ciAt(100)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciWindowKey:   timeText(window),
		}, ciPositionSeed{})
		h.clock.Advance(roundStart.Sub(h.clock.Now()))
		runs := make([]fakegithub.WorkflowRun, 0, 1200)
		for i := 1; i <= 1200; i++ {
			runs = append(runs, ciFakeRun(int64(i), "test", "main", fmt.Sprintf("c%d", i),
				"completed", "success", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, int64(i))))
		}
		h.gh.SetWorkflowRuns(h.project, runs...)

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget := newCIFetchBudget(h.m)
		result, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4: %v", err)
		}
		if result.Outcome.Kind != ciWindowFullyRead || !result.Outcome.End.Equal(window) {
			t.Fatalf("outcome = %+v, want fully read one-second window", result.Outcome)
		}
		if len(result.Runs) != 1000 || len(result.Pending) != 1000 {
			t.Fatalf("result = runs %d pending %d, want 1000 1000", len(result.Runs), len(result.Pending))
		}
		if result.Runs[0].ID != 1200 || result.Runs[len(result.Runs)-1].ID != 201 {
			t.Errorf("runs = first %d last %d, want first 1200 last 201",
				result.Runs[0].ID, result.Runs[len(result.Runs)-1].ID)
		}
		if budget.list != 10 {
			t.Errorf("budget list = %d, want 10", budget.list)
		}
		queries := ciWindowListQueries(t, h)
		if len(queries) != 10 {
			t.Fatalf("queries = %d, want 10", len(queries))
		}
		created := ciWindowCreatedRange(since, window)
		for i, values := range queries {
			ciWindowAssertListQuery(t, values, i+1, created)
		}

		applyCIHistoryStep4(t, h, result, ciConsumedAll(result.Pending))
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(window) {
			t.Errorf("since = %q, want %q", keys[ciSinceKey], timeText(window))
		}
		if _, ok := keys[ciWindowKey]; ok {
			t.Errorf("window = %q, want cleared", keys[ciWindowKey])
		}
	})

	t.Run("partial pages are discarded and the one second window is reread", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := ciAt(0)
		window := ciAt(1)
		roundStart := ciAt(100)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciWindowKey:   timeText(window),
		}, ciPositionSeed{})
		h.clock.Advance(roundStart.Sub(h.clock.Now()))
		runs := make([]fakegithub.WorkflowRun, 0, 250)
		for i := 1; i <= 250; i++ {
			runs = append(runs, ciFakeRun(int64(i), "test", "main", fmt.Sprintf("c%d", i),
				"completed", "success", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, int64(i))))
		}
		h.gh.SetWorkflowRuns(h.project, runs...)

		budget, advance := newCIHistoryClockBudget(h.clock.Now())
		var once sync.Once
		h.gh.KillAt("GET /repos/{owner}/{repo}/actions/runs", fakegithub.HookAfter, func() {
			once.Do(func() { advance(61 * time.Second) })
		})
		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		first, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4 first round: %v", err)
		}
		if first.Outcome.Kind != ciWindowKept || !first.Outcome.End.Equal(window) {
			t.Fatalf("first outcome = %+v, want kept at %v", first.Outcome, window)
		}
		if len(first.Runs) != 0 || len(first.Tracked) != 0 || len(first.Pending) != 0 {
			t.Errorf("first result = runs %d tracked %d pending %d, want none",
				len(first.Runs), len(first.Tracked), len(first.Pending))
		}
		if budget.list != 1 || len(h.gh.Requests()) != 1 {
			t.Errorf("first requests = budget %d recorded %d, want 1", budget.list, len(h.gh.Requests()))
		}
		applyCIHistoryStep4(t, h, first, nil)
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(since) || keys[ciWindowKey] != timeText(window) {
			t.Errorf("positions after partial read = %v, want since %q window %q",
				keys, timeText(since), timeText(window))
		}

		in = ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget = newCIFetchBudget(h.m)
		second, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4 second round: %v", err)
		}
		if second.Outcome.Kind != ciWindowFullyRead || len(second.Runs) != 250 || len(second.Pending) != 250 {
			t.Fatalf("second outcome = %+v runs %d pending %d, want fully read 250 250",
				second.Outcome, len(second.Runs), len(second.Pending))
		}
		if budget.list != 3 || len(h.gh.Requests()) != 4 {
			t.Errorf("round two requests = budget %d recorded %d, want 3 and 4", budget.list, len(h.gh.Requests()))
		}
		queries := ciWindowListQueries(t, h)
		created := ciWindowCreatedRange(since, window)
		for i, values := range queries[1:] {
			ciWindowAssertListQuery(t, values, i+1, created)
		}
		applyCIHistoryStep4(t, h, second, ciConsumedAll(second.Pending))
		_, keys = loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(window) {
			t.Errorf("since after reread = %q, want %q", keys[ciSinceKey], timeText(window))
		}
		if _, ok := keys[ciWindowKey]; ok {
			t.Errorf("window after reread = %q, want cleared", keys[ciWindowKey])
		}
	})

	t.Run("multi-second partial pages shrink endpoint to midpoint", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := ciAt(0)
		window := ciAt(5)
		roundStart := ciAt(100)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciWindowKey:   timeText(window),
		}, ciPositionSeed{})
		h.clock.Advance(roundStart.Sub(h.clock.Now()))
		runs := make([]fakegithub.WorkflowRun, 0, 250)
		for i := 1; i <= 250; i++ {
			runs = append(runs, ciFakeRun(int64(i), "test", "main", fmt.Sprintf("c%d", i),
				"completed", "success", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, int64(i))))
		}
		h.gh.SetWorkflowRuns(h.project, runs...)

		budget, advance := newCIHistoryClockBudget(h.clock.Now())
		var once sync.Once
		h.gh.KillAt("GET /repos/{owner}/{repo}/actions/runs", fakegithub.HookAfter, func() {
			once.Do(func() { advance(61 * time.Second) })
		})
		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		first, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4 first round: %v", err)
		}
		if first.Outcome.Kind != ciWindowShrunk || !first.Outcome.NextEnd.Equal(ciAt(2)) {
			t.Fatalf("first outcome = %+v, want shrunk to midpoint %v", first.Outcome, ciAt(2))
		}
		if len(first.Runs) != 0 || len(first.Tracked) != 0 || len(first.Pending) != 0 {
			t.Errorf("first result = runs %d tracked %d pending %d, want none",
				len(first.Runs), len(first.Tracked), len(first.Pending))
		}
		if budget.list != 1 {
			t.Errorf("first budget list = %d, want 1", budget.list)
		}
		applyCIHistoryStep4(t, h, first, nil)
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(since) || keys[ciWindowKey] != timeText(ciAt(2)) {
			t.Errorf("positions after shrink = %v, want since %q window %q",
				keys, timeText(since), timeText(ciAt(2)))
		}

		in = ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		budget = newCIFetchBudget(h.m)
		second, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4 second round: %v", err)
		}
		if second.Outcome.Kind != ciWindowFullyRead || !second.Outcome.End.Equal(ciAt(2)) {
			t.Fatalf("second outcome = %+v, want fully read at %v", second.Outcome, ciAt(2))
		}
		if len(second.Runs) != 250 || len(second.Pending) != 250 {
			t.Fatalf("second result = runs %d pending %d, want 250 250", len(second.Runs), len(second.Pending))
		}
		if budget.list != 3 {
			t.Errorf("second budget list = %d, want 3 pages", budget.list)
		}
		queries := ciWindowListQueries(t, h)
		if len(queries) != 4 {
			t.Fatalf("queries = %d, want 4", len(queries))
		}
		for i, values := range queries[1:] {
			ciWindowAssertListQuery(t, values, i+1, ciWindowCreatedRange(since, ciAt(2)))
		}
		applyCIHistoryStep4(t, h, second, ciConsumedAll(second.Pending))
		_, keys = loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(ciAt(2)) {
			t.Errorf("since after half interval = %q, want %q", keys[ciSinceKey], timeText(ciAt(2)))
		}
		if _, ok := keys[ciWindowKey]; ok {
			t.Errorf("window after half interval = %q, want cleared", keys[ciWindowKey])
		}
	})

	t.Run("over-cap shrink with no budget keeps shrunk endpoint", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := ciAt(0)
		window := ciAt(10)
		roundStart := ciAt(100)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciWindowKey:   timeText(window),
		}, ciPositionSeed{})
		h.clock.Advance(roundStart.Sub(h.clock.Now()))
		runs := make([]fakegithub.WorkflowRun, 0, 1200)
		for i := 1; i <= 1200; i++ {
			runs = append(runs, ciFakeRun(int64(i), "test", "main", fmt.Sprintf("c%d", i),
				"completed", "success", 1, ciAt(0), ciAt(1), ciAt(2), ciRunURL(h.project, int64(i))))
		}
		h.gh.SetWorkflowRuns(h.project, runs...)

		budget, advance := newCIHistoryClockBudget(h.clock.Now())
		var once sync.Once
		h.gh.KillAt("GET /repos/{owner}/{repo}/actions/runs", fakegithub.HookAfter, func() {
			once.Do(func() { advance(61 * time.Second) })
		})
		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		result, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4: %v", err)
		}
		if result.Outcome.Kind != ciWindowShrunk || !result.Outcome.NextEnd.Equal(ciAt(5)) {
			t.Fatalf("outcome = %+v, want shrunk to midpoint %v", result.Outcome, ciAt(5))
		}
		if len(result.Runs) != 0 || len(result.Tracked) != 0 || len(result.Pending) != 0 {
			t.Errorf("result = runs %d tracked %d pending %d, want none",
				len(result.Runs), len(result.Tracked), len(result.Pending))
		}
		if budget.list != 1 || len(h.gh.Requests()) != 1 {
			t.Errorf("requests = budget %d recorded %d, want 1", budget.list, len(h.gh.Requests()))
		}
		applyCIHistoryStep4(t, h, result, nil)
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(since) || keys[ciWindowKey] != timeText(ciAt(5)) {
			t.Errorf("positions = %v, want since %q window %q",
				keys, timeText(since), timeText(ciAt(5)))
		}
	})

	t.Run("timed out before the first request leaves positions unchanged", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := ciAt(0)
		window := ciAt(50)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciWindowKey:   timeText(window),
		}, ciPositionSeed{})
		h.clock.Advance(100 * time.Second)
		in := ciHistoryRoundInput(t, h.m, h.id)
		budget := newCIFetchBudget(h.m)
		budget.startedAt = h.clock.Now().Add(-61 * time.Second)
		result, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
		if err != nil {
			t.Fatalf("step 4: %v", err)
		}
		if result.Outcome.Kind != ciWindowUnchanged {
			t.Fatalf("outcome = %+v, want unchanged", result.Outcome)
		}
		if len(h.gh.Requests()) != 0 || budget.list != 0 {
			t.Errorf("requests = %d budget list %d, want none", len(h.gh.Requests()), budget.list)
		}
		applyCIHistoryStep4(t, h, result, nil)
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(since) || keys[ciWindowKey] != timeText(window) {
			t.Errorf("positions = %v, want since %q window %q unchanged",
				keys, timeText(since), timeText(window))
		}
	})
}

func TestCIHistoryPositionAdvance(t *testing.T) {
	t.Parallel()

	t.Run("full read advances to endpoint and clears window", func(t *testing.T) {
		t.Parallel()

		current := ciWindowPosition{Since: ciAt(0), Window: ciAt(5), HasWindow: true}
		next := advanceCIWindowPosition(current, ciAt(100), ciWindowOutcome{
			Kind: ciWindowFullyRead,
			End:  ciAt(5),
		}, nil)
		if !next.Since.Equal(ciAt(5)) || next.HasWindow {
			t.Errorf("next = %+v, want since %v without window", next, ciAt(5))
		}
	})

	t.Run("full read ending at round start keeps five minute overlap", func(t *testing.T) {
		t.Parallel()

		current := ciWindowPosition{Since: ciAt(0), Window: ciAt(400), HasWindow: true}
		next := advanceCIWindowPosition(current, ciAt(400), ciWindowOutcome{
			Kind: ciWindowFullyRead,
			End:  ciAt(400),
		}, nil)
		if !next.Since.Equal(ciAt(100)) || next.HasWindow {
			t.Errorf("next = %+v, want since %v without window", next, ciAt(100))
		}
	})

	t.Run("never moves position backward", func(t *testing.T) {
		t.Parallel()

		current := ciWindowPosition{Since: ciAt(97), Window: ciAt(5), HasWindow: true}
		next := advanceCIWindowPosition(current, ciAt(100), ciWindowOutcome{
			Kind: ciWindowFullyRead,
			End:  ciAt(100),
		}, nil)
		if !next.Since.Equal(ciAt(97)) || next.HasWindow {
			t.Errorf("overlap next = %+v, want since %v without window", next, ciAt(97))
		}
		next = advanceCIWindowPosition(current, ciAt(100), ciWindowOutcome{
			Kind: ciWindowFullyRead,
			End:  ciAt(50),
		}, nil)
		if !next.Since.Equal(ciAt(97)) {
			t.Errorf("earlier end next = %+v, want since %v", next, ciAt(97))
		}
		next = advanceCIWindowPosition(current, ciAt(100), ciWindowOutcome{
			Kind: ciWindowFullyRead,
			End:  ciAt(50),
			Pending: []ciRun{
				{ID: 1, CreatedAt: ciAt(3)},
			},
		}, map[int64]struct{}{1: {}})
		if !next.Since.Equal(ciAt(97)) {
			t.Errorf("partial next = %+v, want since %v", next, ciAt(97))
		}
	})

	t.Run("partial consumption advances to latest consumed creation and keeps window", func(t *testing.T) {
		t.Parallel()

		current := ciWindowPosition{Since: ciAt(0), Window: ciAt(5), HasWindow: true}
		outcome := ciWindowOutcome{
			Kind: ciWindowFullyRead,
			End:  ciAt(5),
			Pending: []ciRun{
				{ID: 1, CreatedAt: ciAt(2)},
				{ID: 2, CreatedAt: ciAt(4)},
				{ID: 3, CreatedAt: ciAt(6)},
			},
		}
		next := advanceCIWindowPosition(current, ciAt(100), outcome, map[int64]struct{}{1: {}, 2: {}, 99: {}})
		if !next.Since.Equal(ciAt(4)) || !next.HasWindow || !next.Window.Equal(ciAt(5)) {
			t.Errorf("partial next = %+v, want since %v window %v", next, ciAt(4), ciAt(5))
		}
		next = advanceCIWindowPosition(current, ciAt(100), outcome, map[int64]struct{}{1: {}, 2: {}, 3: {}})
		if !next.Since.Equal(ciAt(5)) || next.HasWindow {
			t.Errorf("all consumed next = %+v, want since %v without window", next, ciAt(5))
		}
		next = advanceCIWindowPosition(current, ciAt(100), outcome, nil)
		if !reflect.DeepEqual(next, current) {
			t.Errorf("none consumed next = %+v, want %+v", next, current)
		}
	})

	t.Run("shrunk and kept outcomes update only the window endpoint", func(t *testing.T) {
		t.Parallel()

		current := ciWindowPosition{Since: ciAt(0), Window: ciAt(9), HasWindow: true}
		shrunk := advanceCIWindowPosition(current, ciAt(100), ciWindowOutcome{
			Kind:    ciWindowShrunk,
			Start:   ciAt(0),
			End:     ciAt(9),
			NextEnd: ciAt(3),
		}, nil)
		wantShrunk := ciWindowPosition{Since: ciAt(0), Window: ciAt(3), HasWindow: true}
		if !reflect.DeepEqual(shrunk, wantShrunk) {
			t.Errorf("shrunk = %+v, want %+v", shrunk, wantShrunk)
		}
		kept := advanceCIWindowPosition(ciWindowPosition{Since: ciAt(0)}, ciAt(100), ciWindowOutcome{
			Kind:  ciWindowKept,
			Start: ciAt(0),
			End:   ciAt(1),
		}, nil)
		wantKept := ciWindowPosition{Since: ciAt(0), Window: ciAt(1), HasWindow: true}
		if !reflect.DeepEqual(kept, wantKept) {
			t.Errorf("kept = %+v, want %+v", kept, wantKept)
		}
		unchanged := advanceCIWindowPosition(current, ciAt(100), ciWindowOutcome{Kind: ciWindowUnchanged}, nil)
		if !reflect.DeepEqual(unchanged, current) {
			t.Errorf("unchanged = %+v, want %+v", unchanged, current)
		}
	})

	t.Run("clock rollback skips listing without shrinking position", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(10)
		since := ciAt(10)
		window := ciAt(20)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciWindowKey:   timeText(window),
		}, ciPositionSeed{})
		h.clock.Advance(5 * time.Second)
		h.gh.SetWorkflowRuns(h.project, ciFakeRun(1, "test", "main", "c1",
			"completed", "success", 1, ciAt(7), ciAt(8), ciAt(9), ciRunURL(h.project, 1)))

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		result, err := h.m.fetchCIHistoryStep4(t.Context(), in, newCIFetchBudget(h.m))
		if err != nil {
			t.Fatalf("step 4: %v", err)
		}
		if result.Outcome.Kind != ciWindowUnchanged {
			t.Fatalf("outcome = %+v, want unchanged", result.Outcome)
		}
		if len(h.gh.Requests()) != 0 {
			t.Errorf("requests = %v, want none", ciHistoryRequestDescriptions(h))
		}
		applyCIHistoryStep4(t, h, result, nil)
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(since) || keys[ciWindowKey] != timeText(window) {
			t.Errorf("positions = %v, want since %q window %q unchanged",
				keys, timeText(since), timeText(window))
		}
	})

	t.Run("valid positions preserve recheck and judged keys", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := ciAt(0)
		window := ciAt(5)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey:       timeText(baseline),
			ciSinceKey:          timeText(since),
			ciWindowKey:         timeText(window),
			ciRecheckKey:        ciRecheckPending,
			ciJudgedPositionKey: ciNoJudgedRoundValue,
		}, ciPositionSeed{})
		h.clock.Advance(100 * time.Second)

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		result, err := h.m.fetchCIHistoryStep4(t.Context(), in, newCIFetchBudget(h.m))
		if err != nil {
			t.Fatalf("step 4: %v", err)
		}
		if result.ResetBaseline {
			t.Fatalf("valid baseline reported reset: %+v", result)
		}
		if result.Recheck != ciRecheckPending {
			t.Errorf("result recheck = %q, want %q", result.Recheck, ciRecheckPending)
		}
		applyCIHistoryStep4(t, h, result, nil)
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(window) {
			t.Errorf("since = %q, want %q", keys[ciSinceKey], timeText(window))
		}
		if _, ok := keys[ciWindowKey]; ok {
			t.Errorf("window = %q, want cleared", keys[ciWindowKey])
		}
		if keys[ciRecheckKey] != ciRecheckPending {
			t.Errorf("ci.recheck = %q, want preserved %q", keys[ciRecheckKey], ciRecheckPending)
		}
		if keys[ciJudgedPositionKey] != ciNoJudgedRoundValue {
			t.Errorf("ci.judged = %q, want preserved %q", keys[ciJudgedPositionKey], ciNoJudgedRoundValue)
		}
	})
}

func TestCIHistoryRebaselineBadPositions(t *testing.T) {
	t.Parallel()

	valid := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	validSince := valid.Add(-ciBaselineSpan)
	validWindow := valid.Add(time.Hour)
	cases := []struct {
		name        string
		ciKeys      map[string]string
		problemKey  string
		wantErr     bool
		wantMissing bool
	}{
		{
			name: "invalid baseline",
			ciKeys: map[string]string{
				ciBaselineKey: "not-a-time",
				ciSinceKey:    timeText(validSince),
				ciWindowKey:   timeText(validWindow),
			},
			problemKey: ciBaselineKey,
			wantErr:    true,
		},
		{
			name: "invalid since",
			ciKeys: map[string]string{
				ciBaselineKey: timeText(valid),
				ciSinceKey:    "not-a-time",
				ciWindowKey:   timeText(validWindow),
			},
			problemKey: ciSinceKey,
			wantErr:    true,
		},
		{
			name: "invalid window",
			ciKeys: map[string]string{
				ciBaselineKey: timeText(valid),
				ciSinceKey:    timeText(validSince),
				ciWindowKey:   "not-a-time",
			},
			problemKey: ciWindowKey,
			wantErr:    true,
		},
		{
			name: "only baseline",
			ciKeys: map[string]string{
				ciBaselineKey: timeText(valid),
				ciWindowKey:   timeText(validWindow),
			},
			problemKey: ciSinceKey,
		},
		{
			name: "only since",
			ciKeys: map[string]string{
				ciSinceKey:  timeText(validSince),
				ciWindowKey: timeText(validWindow),
			},
			problemKey: ciBaselineKey,
		},
		{
			name: "missing both keys with residual window",
			ciKeys: map[string]string{
				ciWindowKey: timeText(validWindow),
			},
			wantMissing: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			resetAt := ciAt(100)
			h := newCIHarness(t)
			h.clock.Advance(resetAt.Sub(h.clock.Now()))
			if err := h.m.gh.Authenticate(t.Context()); err != nil {
				t.Fatalf("authenticate fake GitHub: %v", err)
			}
			initial := mergeCIKeys(ciOtherPositionKeys(), tc.ciKeys)
			failing, failingSince := ciSeedFailureState(t)
			seed := ciPositionSeed{targetHead: "tip", ciFailing: failing, ciFailingSince: failingSince}
			seedCIHistoryPosition(t, h.m.db, h.id, initial, seed)
			insertCIHistoryRows(t, h.m.db, h.id, ciAt(-30))

			ctx, logs := registerCapturedContext()
			in, err := h.m.loadRound(ctx, h.id)
			if err != nil {
				t.Fatalf("loadRound: %v", err)
			}
			in.startedAt = h.clock.Now()
			beforeRow, beforeKeys := loadCIHistoryRow(t, h.m.db, h.id)
			beforeCounts := countCIHistoryRows(t, h.m.db, h.id)
			result, err := h.m.fetchCIHistoryStep4(ctx, in, nil)
			if err != nil {
				t.Fatalf("step 4: %v", err)
			}
			if !result.ResetBaseline || !result.ResetAt.Equal(resetAt) {
				t.Fatalf("reset = %v at %v, want true at %v", result.ResetBaseline, result.ResetAt, resetAt)
			}
			if len(h.gh.Requests()) != 0 {
				t.Errorf("requests = %v, want none", ciHistoryRequestDescriptions(h))
			}
			afterRow, afterKeys := loadCIHistoryRow(t, h.m.db, h.id)
			if !reflect.DeepEqual(afterRow, beforeRow) || !reflect.DeepEqual(afterKeys, beforeKeys) {
				t.Errorf("fetch changed positions before write stage: row %+v keys %v", afterRow, afterKeys)
			}
			if !reflect.DeepEqual(countCIHistoryRows(t, h.m.db, h.id), beforeCounts) {
				t.Errorf("fetch changed history rows")
			}
			warns := ciHistoryWarnings(t, logs.String())
			if tc.wantMissing {
				if len(warns) != 0 {
					t.Errorf("missing baseline warnings = %+v, want none", warns)
				}
			} else {
				requireCIWarningRecord(t, warns, h.project, tc.problemKey, tc.wantErr)
			}

			applyCIHistoryStep4(t, h, result, nil)
			wantKeys := expectedResetCIKeys(initial, resetAt)
			requireCIBaselineReset(t, h.m.db, h.id, wantKeys, resetAt, seed)
			counts := countCIHistoryRows(t, h.m.db, h.id)
			if counts["external_ci_attempts"] != 1 || counts["external_ci_tracked"] != 1 ||
				counts["external_ci_carried"] != 1 {
				t.Errorf("history rows = %v, want 1 each", counts)
			}

			h.clock.Advance(time.Minute)
			nextCtx, nextLogs := registerCapturedContext()
			nextIn, err := h.m.loadRound(nextCtx, h.id)
			if err != nil {
				t.Fatalf("loadRound after reset: %v", err)
			}
			nextIn.startedAt = h.clock.Now()
			next, err := h.m.fetchCIHistoryStep4(nextCtx, nextIn, nil)
			if err != nil {
				t.Fatalf("step 4 after reset: %v", err)
			}
			if next.ResetBaseline {
				t.Errorf("valid reset positions reported broken: %+v", next)
			}
			if nextWarns := ciHistoryWarnings(t, nextLogs.String()); len(nextWarns) != 0 {
				t.Errorf("second round warnings = %+v, want none", nextWarns)
			}
		})
	}
}

func TestCIHistoryWindowClassification(t *testing.T) {
	t.Parallel()

	t.Run("skips tracked and unfinished carried runs and queues only missing attempts", func(t *testing.T) {
		t.Parallel()

		baseline := ciAt(0)
		since := ciAt(0)
		window := ciAt(10)
		roundStart := ciAt(100)
		h := newCIWindowHarness(t, map[string]string{
			ciBaselineKey: timeText(baseline),
			ciSinceKey:    timeText(since),
			ciWindowKey:   timeText(window),
		}, ciPositionSeed{})
		h.clock.Advance(roundStart.Sub(h.clock.Now()))

		seedCITracked(t, h.m, h.id, ciTrackedRow{
			Run: 1, Commit: "c-tracked", CreatedAt: ciAt(1),
		})
		seedCICarried(t, h.m, h.id,
			ciCarriedRow{Commit: "c-open", CreatedAt: ciAt(1), Listing: ciCarriedListingOpen},
			ciCarriedRow{Commit: "c-done", CreatedAt: ciAt(1), Listing: ciCarriedListingDone},
		)
		seedCITracked(t, h.m, h.id, ciTrackedRow{
			Run: 3, Commit: "c-done", CreatedAt: ciAt(1),
		})
		seedCIAttempts(t, h.m, h.id,
			ciAttemptRow{
				Run: 12, Attempt: 1, Commit: "c-complete", CreatedAt: ciAt(3),
				StartedAt: ciAt(3), FinishedAt: ciAt(4), Conclusion: "success",
				URL: ciRunURL(h.project, 12),
			},
			ciAttemptRow{
				Run: 13, Attempt: 1, Commit: "c-retry", CreatedAt: ciAt(2),
				StartedAt: ciAt(2), FinishedAt: ciAt(3), Conclusion: "success",
				URL: ciRunURL(h.project, 13),
			},
		)

		h.gh.SetWorkflowRuns(h.project,
			ciFakeRun(10, "test", "main", "c-run", "in_progress", "", 2,
				ciAt(5), ciAt(5), ciAt(6), ciRunURL(h.project, 10)),
			ciFakeRun(11, "test", "main", "c-new", "completed", "success", 2,
				ciAt(4), ciAt(4), ciAt(5), ciRunURL(h.project, 11)),
			ciFakeRun(12, "test", "main", "c-complete", "completed", "success", 1,
				ciAt(3), ciAt(3), ciAt(4), ciRunURL(h.project, 12)),
			ciFakeRun(13, "test", "main", "c-retry", "completed", "success", 2,
				ciAt(2), ciAt(2), ciAt(3), ciRunURL(h.project, 13)),
			ciFakeRun(4, "test", "main", "c-done", "completed", "success", 1,
				ciAt(1), ciAt(1), ciAt(2), ciRunURL(h.project, 4)),
			ciFakeRun(2, "test", "main", "c-open", "completed", "success", 1,
				ciAt(1), ciAt(1), ciAt(2), ciRunURL(h.project, 2)),
			ciFakeRun(1, "test", "main", "c-tracked", "completed", "success", 1,
				ciAt(1), ciAt(1), ciAt(2), ciRunURL(h.project, 1)),
		)

		in := ciHistoryRoundInput(t, h.m, h.id)
		in.startedAt = h.clock.Now()
		result, err := h.m.fetchCIHistoryStep4(t.Context(), in, newCIFetchBudget(h.m))
		if err != nil {
			t.Fatalf("step 4: %v", err)
		}
		if result.Outcome.Kind != ciWindowFullyRead || !result.Outcome.End.Equal(window) {
			t.Fatalf("outcome = %+v, want fully read at %v", result.Outcome, window)
		}
		if len(result.Runs) != 7 {
			t.Errorf("deduped runs = %d, want 7", len(result.Runs))
		}
		if len(result.Tracked) != 1 {
			t.Fatalf("tracked = %+v, want only in-progress run", result.Tracked)
		}
		tracked := result.Tracked[0]
		if tracked.Run != 10 || tracked.Commit != "c-run" || !tracked.CreatedAt.Equal(ciAt(5)) ||
			!tracked.LastReadAt.IsZero() || !tracked.TrackedAt.Equal(h.clock.Now()) {
			t.Errorf("tracked row = %+v", tracked)
		}
		pendingIDs := make([]int64, len(result.Pending))
		for i, run := range result.Pending {
			pendingIDs[i] = run.ID
		}
		if !slices.Equal(pendingIDs, []int64{11, 13}) {
			t.Errorf("pending = %v, want [11 13]", pendingIDs)
		}
		requests := h.gh.Requests()
		if len(requests) != 1 || requests[0].Path != "/repos/"+h.project+"/actions/runs" {
			t.Errorf("requests = %v, want one run list request", ciHistoryRequestDescriptions(h))
		}

		applyCIHistoryStep4(t, h, result, map[int64]struct{}{11: {}})
		_, keys := loadCIHistoryRow(t, h.m.db, h.id)
		if keys[ciSinceKey] != timeText(ciAt(4)) {
			t.Errorf("since after partial step 5 = %q, want %q", keys[ciSinceKey], timeText(ciAt(4)))
		}
		if keys[ciWindowKey] != timeText(window) {
			t.Errorf("window after partial step 5 = %q, want %q", keys[ciWindowKey], timeText(window))
		}
		ids := ciHistoryTrackedIDs(t, h.m, h.id)
		if !slices.Equal(ids, []int64{1, 3, 10}) {
			t.Errorf("stored tracked = %v, want [1 3 10]", ids)
		}
		if count := ciHistoryAttemptCount(t, h.m, h.id); count != 2 {
			t.Errorf("attempt rows = %d, want 2 seeded only", count)
		}
	})

	t.Run("dedupes repeated run IDs", func(t *testing.T) {
		t.Parallel()

		got := dedupeCIRuns([]ciRun{
			{ID: 1, Commit: "first"},
			{ID: 2, Commit: "second"},
			{ID: 1, Commit: "duplicate"},
		})
		want := []ciRun{{ID: 1, Commit: "first"}, {ID: 2, Commit: "second"}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("dedupeCIRuns = %+v, want %+v", got, want)
		}
	})
}

func TestCIHistoryWindowBaselineCatchup2500(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	since := baseline.Add(-ciBaselineSpan)
	h := newCICarriedHarness(t, nil)
	h.seedHistoryPosition(map[string]string{
		ciBaselineKey: timeText(baseline),
		ciSinceKey:    timeText(since),
		ciRecheckKey:  ciRecheckPending,
	})
	mid1 := since.Add(baseline.Sub(since) / 2)
	mid2 := mid1.Add(baseline.Sub(mid1) / 2)

	var runs []fakegithub.WorkflowRun
	id := int64(1)
	addOld := func(count int, start time.Time) {
		for i := 0; i < count; i++ {
			created := start.Add(time.Duration(i+1) * time.Second)
			commit := fmt.Sprintf("c%04d", id)
			runs = append(runs, ciFakeRun(id, "CI", "main", commit, "completed", "success", 1,
				created, created.Add(time.Second), created.Add(2*time.Second), ciRunURL(h.project, id)))
			id++
		}
	}
	addOld(900, since)
	addOld(900, mid1)
	addOld(700, mid2)
	r1 := ciFakeRun(3001, "build", "main", "cLatest", "in_progress", "", 1,
		baseline.Add(-24*time.Hour), baseline.Add(-24*time.Hour+time.Second), baseline.Add(-24*time.Hour+time.Second),
		ciRunURL(h.project, 3001))
	r2 := ciFakeRun(3002, "e2e", "main", "cLatest", "in_progress", "", 1,
		baseline.Add(-24*time.Hour+5*time.Second), baseline.Add(-24*time.Hour+6*time.Second), baseline.Add(-24*time.Hour+6*time.Second),
		ciRunURL(h.project, 3002))
	runs = append(runs, r1, r2)
	h.gh.SetWorkflowRuns(h.project, runs...)

	// Round 1 judges the startup snapshot and deletes ci.recheck; the full
	// created range exceeds 1000, so it shrinks to mid1 and reads the 900-run
	// interval in the same round, advancing since to mid1.
	h.mustRun()
	ciAssertChanges(t, h.m, nil)
	_, keys := loadCIHistoryRow(t, h.m.db, h.id)
	if _, ok := keys[ciRecheckKey]; ok {
		t.Errorf("ci.recheck was not deleted after round 1: %v", keys)
	}
	if keys[ciSinceKey] != timeText(mid1) {
		t.Fatalf("since after round 1 = %q, want %q", keys[ciSinceKey], timeText(mid1))
	}
	if _, ok := keys[ciWindowKey]; ok {
		t.Errorf("ci.window after round 1 = %q, want absent", keys[ciWindowKey])
	}
	if got := countCIHistoryRows(t, h.m.db, h.id)["external_ci_attempts"]; got != 900 {
		t.Errorf("attempts after round 1 = %d, want 900", got)
	}

	// Round 2 shrinks [mid1, baseline] to mid2 in the same round and reads the
	// second 900-run interval.
	h.mustRun()
	ciAssertChanges(t, h.m, nil)
	_, keys = loadCIHistoryRow(t, h.m.db, h.id)
	if keys[ciSinceKey] != timeText(mid2) {
		t.Fatalf("since after round 2 = %q, want %q", keys[ciSinceKey], timeText(mid2))
	}
	if _, ok := keys[ciWindowKey]; ok {
		t.Errorf("ci.window after round 2 = %q, want absent", keys[ciWindowKey])
	}
	if got := countCIHistoryRows(t, h.m.db, h.id)["external_ci_attempts"]; got != 1800 {
		t.Errorf("attempts after round 2 = %d, want 1800", got)
	}

	// R2 fails between round 2 and round 4.
	h.setRun(ciFakeRun(3002, "e2e", "main", "cLatest", "completed", "failure", 1,
		baseline.Add(-24*time.Hour+5*time.Second), baseline.Add(-24*time.Hour+6*time.Second), baseline.Add(10*time.Second),
		ciRunURL(h.project, 3002), ciFakeJob("unit", "completed", "failure", baseline.Add(10*time.Second))))

	// Round 3 fails only when listing with created; Step 2 succeeds, but the
	// failed round writes nothing.
	before := dbtest.Dump(t, h.m.db)
	var sawCreated atomic.Bool
	h.proxy.setFail(func(r *http.Request) bool {
		_, ok := r.URL.Query()["created"]
		if ok {
			sawCreated.Store(true)
		}
		return ok
	})
	if err := h.run(); err == nil {
		t.Fatal("round 3 succeeded while the created run list was failing")
	}
	h.proxy.setFail(nil)
	if !sawCreated.Load() {
		t.Fatal("round 3 never issued a created query")
	}
	if after := dbtest.Dump(t, h.m.db); after != before {
		t.Errorf("failed round 3 changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	ciAssertChanges(t, h.m, nil)
	_, keys = loadCIHistoryRow(t, h.m.db, h.id)
	if keys[ciSinceKey] != timeText(mid2) {
		t.Fatalf("since after round 3 = %q, want %q", keys[ciSinceKey], timeText(mid2))
	}
	if _, ok := keys[ciWindowKey]; ok {
		t.Errorf("ci.window after round 3 = %q, want absent", keys[ciWindowKey])
	}

	// Round 4 reads [mid2, baseline] in one round: R2 has already failed and
	// emits failed; R1 is still in progress and enters the tracked table.
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, baseline.Add(10*time.Second), TargetCIFailedData{
			Commit: "cLatest", Failed: []string{"unit"}, URL: ciRunURL(h.project, 3002),
		}),
	})
	tracked := ciCarriedTracked(t, h.m, h.id)
	if len(tracked) != 1 || tracked[0].Run != 3001 || tracked[0].Commit != "cLatest" {
		t.Errorf("tracked after round 4 = %+v, want R1 only", tracked)
	}
	if got := countCIHistoryRows(t, h.m.db, h.id)["external_ci_attempts"]; got != 2501 {
		t.Errorf("attempts after round 4 = %d, want 2501", got)
	}

	// R1 ends after round 4; the tracked read produces the finished change and
	// removes the tracked row.
	h.advanceTo(baseline.Add(21 * time.Second))
	h.setRun(ciFakeRun(3001, "build", "main", "cLatest", "completed", "success", 1,
		baseline.Add(-24*time.Hour), baseline.Add(-24*time.Hour+time.Second), baseline.Add(20*time.Second),
		ciRunURL(h.project, 3001), ciFakeJob("build", "completed", "success", baseline.Add(20*time.Second))))
	h.mustRun()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, baseline.Add(10*time.Second), TargetCIFailedData{
			Commit: "cLatest", Failed: []string{"unit"}, URL: ciRunURL(h.project, 3002),
		}),
		ciWant(ChangeTargetCIFinished, baseline.Add(20*time.Second), TargetCIFinishedData{
			Commit: "cLatest", Attempt: 1, StartedAt: baseline.Add(-24*time.Hour + time.Second), FinishedAt: baseline.Add(20 * time.Second),
		}),
	})
	if tracked := ciCarriedTracked(t, h.m, h.id); len(tracked) != 0 {
		t.Errorf("tracked after R1 ended = %+v, want none", tracked)
	}
	if got := countCIHistoryRows(t, h.m.db, h.id)["external_ci_attempts"]; got != 2502 {
		t.Errorf("attempts after R1 ended = %d, want 2502", got)
	}

	// Older runs produced no changes, and no list request carried status or
	// head_sha filters.
	changes := h.changes()
	if len(changes) != 2 {
		t.Errorf("changes = %v, want failed and finished only", ciChangeKinds(changes))
	}
	for _, request := range h.gh.Requests() {
		if request.Path != "/repos/example/app/actions/runs" {
			continue
		}
		values, err := url.ParseQuery(request.Query)
		if err != nil {
			t.Fatalf("parse list query %q: %v", request.Query, err)
		}
		if _, ok := values["status"]; ok {
			t.Errorf("list query has status: %v", values)
		}
		if _, ok := values["head_sha"]; ok {
			t.Errorf("list query has head_sha: %v", values)
		}
	}
}

func TestCIHistoryWindowFractionalPositionBoundary(t *testing.T) {
	t.Parallel()

	baseline := ciAt(10)
	since := ciAt(0).Add(500 * time.Millisecond)
	h := newCIHistoryHarness(t, baseline, since)
	h.advanceTo(baseline)
	sameSecond := ciAt(0)
	nextSecond := ciAt(1)
	h.setRun(ciFakeRun(1, "CI", "main", "cBoundary", "in_progress", "", 1,
		sameSecond.Add(300*time.Millisecond), sameSecond.Add(300*time.Millisecond), sameSecond.Add(400*time.Millisecond),
		ciRunURL(h.project, 1)))
	h.setRun(ciFakeRun(2, "CI", "main", "cDoneBoundary", "completed", "success", 1,
		sameSecond.Add(100*time.Millisecond), sameSecond.Add(100*time.Millisecond), ciAt(9),
		ciRunURL(h.project, 2)))
	h.setRun(ciFakeRun(3, "CI", "main", "cNext", "in_progress", "", 1,
		nextSecond, ciAt(2), ciAt(3), ciRunURL(h.project, 3)))
	h.setRun(ciFakeRun(4, "CI", "main", "cDoneNext", "completed", "success", 1,
		nextSecond.Add(100*time.Millisecond), ciAt(2), ciAt(9), ciRunURL(h.project, 4)))

	in := ciHistoryRoundInput(t, h.m, h.id)
	in.startedAt = h.clock.Now()
	budget := newCIFetchBudget(h.m)
	step4, err := h.m.fetchCIHistoryStep4(t.Context(), in, budget)
	if err != nil {
		t.Fatalf("step 4: %v", err)
	}
	if step4.Outcome.Kind != ciWindowFullyRead || !step4.Outcome.End.Equal(baseline) {
		t.Fatalf("step 4 outcome = %+v, want fully read at %v", step4.Outcome, baseline)
	}
	if len(step4.Runs) != 2 {
		t.Fatalf("step 4 runs = %+v, want only next-second runs", step4.Runs)
	}
	if len(step4.Tracked) != 1 || step4.Tracked[0].Run != 3 {
		t.Errorf("step 4 tracked = %+v, want only run 3", step4.Tracked)
	}
	if len(step4.Pending) != 1 || step4.Pending[0].ID != 4 {
		t.Errorf("step 4 pending = %+v, want only run 4", step4.Pending)
	}

	h.mustRun()
	ids := ciHistoryTrackedIDs(t, h.m, h.id)
	if !slices.Equal(ids, []int64{1, 3}) {
		t.Errorf("tracked = %v, want boundary and next-second runs", ids)
	}
	if attempts := ciFoldStoredAttempts(t, h.m, h.id, "cDoneBoundary"); len(attempts) != 1 {
		t.Errorf("boundary completed attempts = %+v, want one from step 2", attempts)
	}
	if attempts := ciFoldStoredAttempts(t, h.m, h.id, "cDoneNext"); len(attempts) != 1 {
		t.Errorf("next-second completed attempts = %+v, want one from step 4", attempts)
	}
	if got := countCIHistoryRows(t, h.m.db, h.id)["external_ci_attempts"]; got != 2 {
		t.Errorf("total attempts = %d, want 2", got)
	}
}
