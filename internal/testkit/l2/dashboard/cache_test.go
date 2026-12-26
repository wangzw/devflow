package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func cacheSetBaseline(t *testing.T, h *testkit.Harness, baseline int64) {
	t.Helper()
	err := dbtx.Write(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Exec(
			"INSERT INTO reconcile_positions (name, project_id, seq) VALUES ('content', 0, ?) "+
				"ON CONFLICT(name, project_id) DO UPDATE SET seq = excluded.seq",
			baseline,
		).Error
	})
	if err != nil {
		t.Fatalf("setting content baseline %d: %v", baseline, err)
	}
}

func cacheLastSeq(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	led := testkit.Resolve[ledger.Service](h)
	var seq int64
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		seq, readErr = led.LastSeq(tx)
		return readErr
	})
	if err != nil {
		t.Fatalf("reading last sequence: %v", err)
	}
	return seq
}

func cacheExec(t *testing.T, h *testkit.Harness, query string, args ...any) {
	t.Helper()
	err := dbtx.Write(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Exec(query, args...).Error
	})
	if err != nil {
		t.Fatalf("executing %q: %v", query, err)
	}
}

// TestReportedContentCacheInvalidation checks that dashboard stats follow rules
// reloads, content baseline writes, and change size readiness or deletion even
// when the ledger sequence does not change.
func TestReportedContentCacheInvalidation(t *testing.T) {
	const bothRules = "  - {event: submitted, require: [reason], tell: [assignee]}\n" +
		"  - {event: approved, require: [reason], tell: [owner]}\n"
	const submittedOnly = "  - {event: submitted, require: [reason], tell: [assignee]}\n"
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, bothRules)
	h := reportedNewHarness(t, rules)
	h.Settle()
	h.Register(dataApp)
	h.Settle()

	arch := h.Session(dataApp, "arch-cache-a")
	eng := h.Session(dataApp, "eng-cache-a")
	cacheSetBaseline(t, h, 0)
	foreign := dataCreateItem(t, arch, map[string]any{"kind": "unit", "title": "cache foreign unit"})
	unit := dataCreateItem(t, arch, map[string]any{"kind": "unit", "title": "cache unit"})
	submitted := reportedRecord(t, eng, "submitted", []int64{unit}, map[string]any{
		"note":   "submitted for cache check",
		"reason": "submitted for cache check",
	})
	reportedRecord(t, arch, "approved", []int64{unit}, map[string]any{
		"note": "approved for cache check",
	})
	h.Settle()
	seq := cacheLastSeq(t, h)

	requireQuality := func(what string, want reconcile.Quality) {
		t.Helper()
		reply := reportedFetch(t, h.URL(), dataApp)
		if got := reportedStatFor(t, reply, dataApp); got != want {
			t.Errorf("%s reported_content = %+v, want %+v", what, got, want)
		}
		if got := cacheLastSeq(t, h); got != seq {
			t.Errorf("%s ledger sequence = %d, want %d", what, got, seq)
		}
	}

	requireQuality("initial", reconcile.Quality{Required: 2, Missing: 1})
	requireQuality("cached repeat", reconcile.Quality{Required: 2, Missing: 1})

	reportedWriteRules(t, rules, submittedOnly)
	dataAdvance(t, h, time.Minute)
	requireQuality("after rules reload", reconcile.Quality{Required: 1})

	reportedWriteRules(t, rules, bothRules)
	dataAdvance(t, h, time.Minute)
	requireQuality("after rules restore", reconcile.Quality{Required: 2, Missing: 1})

	cacheExec(t, h, "UPDATE event_sizes SET state = ?, base = ?, foreign_item = ? WHERE event_id = ?",
		string(ledger.SizeReady), "1111111", int64(foreign), int64(submitted))
	requireQuality("after size ready", reconcile.Quality{Required: 3, Missing: 1, Mismatched: 1})

	cacheExec(t, h, "DELETE FROM event_sizes WHERE event_id = ?", int64(submitted))
	requireQuality("after size delete", reconcile.Quality{Required: 2, Missing: 1})

	cacheExec(t, h, "DELETE FROM reconcile_positions WHERE name = ? AND project_id = ?", "content", 0)
	requireQuality("without content baseline", reconcile.Quality{})
	cacheSetBaseline(t, h, 0)
	requireQuality("after content baseline write", reconcile.Quality{Required: 2, Missing: 1})
}

func cacheRawGet(t *testing.T, target string) []byte {
	t.Helper()
	resp, err := http.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s: %v", target, readErr)
	}
	if closeErr != nil {
		t.Fatalf("closing %s: %v", target, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %s", target, resp.StatusCode, body)
	}
	return body
}

// TestDashboardConcurrentRequests checks that concurrent cold, cached and
// post-write dashboard requests match independent responses for all projects
// and for one selected project.
func TestDashboardConcurrentRequests(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, "")
	h := reportedNewHarness(t, rules)
	h.Settle()
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()
	arch := h.Session(dataApp, "arch-concurrent-a")
	unit := dataCreateItem(t, arch, map[string]any{"kind": "unit", "title": "concurrent unit"})
	dataDecide(t, arch, map[string]any{
		"item": strconv.FormatInt(unit, 10), "question": "Which concurrent choice?",
		"options": []string{"A", "B"}, "choice": "A", "reason": "because", "undo": "none",
	})
	h.Settle()

	urls := func() (string, string) {
		all := h.URL() + "/api/v1/dashboard"
		return all, all + "?project=" + dataApp
	}
	allURL, appURL := urls()
	const workers = 8
	const iterations = 8
	collect := func(label string, allTarget, appTarget string) [][][]byte {
		t.Helper()
		results := make([][][]byte, workers)
		errs := make(chan error, workers*iterations)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < iterations; i++ {
					target := allTarget
					if (w+i)%2 == 1 {
						target = appTarget
					}
					resp, err := http.Get(target)
					if err != nil {
						errs <- fmt.Errorf("%s GET %s: %w", label, target, err)
						return
					}
					body, readErr := io.ReadAll(resp.Body)
					closeErr := resp.Body.Close()
					if combined := errors.Join(readErr, closeErr); combined != nil {
						errs <- fmt.Errorf("%s GET %s: status %d: %w", label, target, resp.StatusCode, combined)
						return
					}
					if resp.StatusCode != http.StatusOK {
						errs <- fmt.Errorf("%s GET %s: status %d", label, target, resp.StatusCode)
						return
					}
					results[w] = append(results[w], body)
				}
			}(w)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		return results
	}
	compare := func(label string, results [][][]byte, wantAll, wantApp []byte) {
		t.Helper()
		for w := range results {
			for i, body := range results[w] {
				want := wantApp
				if (w+i)%2 == 0 {
					want = wantAll
				}
				if !bytes.Equal(body, want) {
					t.Errorf("%s worker %d request %d response differs: got %s want %s", label, w, i, body, want)
					return
				}
			}
		}
	}

	cold := collect("cold", allURL, appURL)
	h.Restart()
	allURL, appURL = urls()
	wantAll := cacheRawGet(t, allURL)
	wantApp := cacheRawGet(t, appURL)
	compare("cold", cold, wantAll, wantApp)

	warm := collect("warm", allURL, appURL)
	compare("warm", warm, wantAll, wantApp)

	writeArch := h.Session(dataApp, "arch-concurrent-write")
	written := dataCreateItem(t, writeArch, map[string]any{"kind": "unit", "title": "concurrent written unit"})
	dataRecord(t, writeArch, "started", []int64{written}, nil)
	h.Settle()
	afterWrite := collect("after write cold", allURL, appURL)
	h.Restart()
	allURL, appURL = urls()
	newWantAll := cacheRawGet(t, allURL)
	newWantApp := cacheRawGet(t, appURL)
	if bytes.Equal(newWantAll, wantAll) {
		t.Fatal("ledger write did not change the all-projects response")
	}
	compare("after write cold", afterWrite, newWantAll, newWantApp)
	afterWriteWarm := collect("after write warm", allURL, appURL)
	compare("after write warm", afterWriteWarm, newWantAll, newWantApp)
}

// TestDashboardConcurrentWrites checks dashboard requests running during
// concurrent ledger writes return complete consistent snapshots and the cached
// response after the writes includes every written item.
func TestDashboardConcurrentWrites(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, "")
	h := reportedNewHarness(t, rules)
	h.Settle()
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()

	arch := h.Session(dataApp, "arch-concurrent-base")
	baseUnit := dataCreateItem(t, arch, map[string]any{"kind": "unit", "title": "concurrent base unit"})
	dataDecide(t, arch, map[string]any{
		"item": strconv.FormatInt(baseUnit, 10), "question": "Base concurrent choice?",
		"options": []string{"A", "B"}, "choice": "A", "reason": "because", "undo": "none",
	})
	h.Settle()
	allURL := h.URL() + "/api/v1/dashboard"
	appURL := allURL + "?project=" + dataApp
	warmAll := cacheRawGet(t, allURL)
	warmApp := cacheRawGet(t, appURL)

	const writers = 4
	const writesEach = 4
	const readers = 8
	const readsEach = 8
	writerSessions := make([]*testkit.FakeSession, writers)
	for w := range writerSessions {
		writerSessions[w] = h.Session(dataApp, fmt.Sprintf("arch-concurrent-writer-%d", w))
	}

	type readResult struct {
		worker int
		iter   int
		body   []byte
	}
	results := make([][]readResult, readers)
	errs := make(chan error, readers*readsEach+writers)
	var wg sync.WaitGroup
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			for i := 0; i < readsEach; i++ {
				target := allURL
				if (r+i)%2 == 1 {
					target = appURL
				}
				resp, err := http.Get(target)
				if err != nil {
					errs <- fmt.Errorf("reader %d GET %s: %w", r, target, err)
					return
				}
				body, readErr := io.ReadAll(resp.Body)
				closeErr := resp.Body.Close()
				if combined := errors.Join(readErr, closeErr); combined != nil {
					errs <- fmt.Errorf("reader %d GET %s: status %d: %w", r, target, resp.StatusCode, combined)
					return
				}
				if resp.StatusCode != http.StatusOK {
					errs <- fmt.Errorf("reader %d GET %s: status %d", r, target, resp.StatusCode)
					return
				}
				results[r] = append(results[r], readResult{worker: r, iter: i, body: body})
			}
		}(r)
	}

	var createdMu sync.Mutex
	var createdIDs []int64
	var writeWG sync.WaitGroup
	for w := 0; w < writers; w++ {
		writeWG.Add(1)
		go func(w int) {
			defer writeWG.Done()
			s := writerSessions[w]
			for i := 0; i < writesEach; i++ {
				title := fmt.Sprintf("concurrent unit %d-%d", w, i)
				created := s.Call("ledger.create", map[string]any{
					"items": []map[string]any{{"kind": "unit", "title": title}},
				})
				if created.Err != nil {
					errs <- fmt.Errorf("writer %d create %d: %w", w, i, created.Err)
					return
				}
				if created.Status != http.StatusOK {
					errs <- fmt.Errorf("writer %d create %d: status %d body %s", w, i, created.Status, created.Body)
					return
				}
				var out dataCreateOutput
				if err := json.Unmarshal(created.Body, &out); err != nil {
					errs <- fmt.Errorf("writer %d create %d body %s: %w", w, i, created.Body, err)
					return
				}
				if len(out.Items) != 1 || out.Items[0].ID == 0 {
					errs <- fmt.Errorf("writer %d create %d body %s: want one item", w, i, created.Body)
					return
				}
				id := out.Items[0].ID
				recorded := s.Call("ledger.record", map[string]any{
					"items": []string{strconv.FormatInt(id, 10)},
					"event": "started",
				})
				if recorded.Err != nil {
					errs <- fmt.Errorf("writer %d record %d: %w", w, i, recorded.Err)
					return
				}
				if recorded.Status != http.StatusOK {
					errs <- fmt.Errorf("writer %d record %d: status %d body %s", w, i, recorded.Status, recorded.Body)
					return
				}
				createdMu.Lock()
				createdIDs = append(createdIDs, id)
				createdMu.Unlock()
			}
		}(w)
	}

	wg.Wait()
	writeWG.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if len(createdIDs) != writers*writesEach {
		t.Fatalf("created items = %d, want %d", len(createdIDs), writers*writesEach)
	}
	allowed := map[int64]bool{baseUnit: true}
	for _, id := range createdIDs {
		allowed[id] = true
	}
	itemList := func(dash dataDashboard) []int64 {
		out := make([]int64, 0)
		for _, task := range dash.Active.Tasks {
			out = append(out, task.Item.ID)
		}
		for _, unit := range dash.Active.Units {
			out = append(out, unit.Item.ID)
		}
		for taskIdx := range dash.Active.Tasks {
			for _, unit := range dash.Active.Tasks[taskIdx].Units {
				out = append(out, unit.Item.ID)
			}
		}
		for _, entry := range dash.Finished {
			out = append(out, entry.Item.ID)
		}
		return out
	}
	itemSet := func(ids []int64) (map[int64]bool, error) {
		out := make(map[int64]bool, len(ids))
		for _, id := range ids {
			if out[id] {
				return nil, fmt.Errorf("item %d appears more than once", id)
			}
			out[id] = true
		}
		return out, nil
	}
	checked := 0
	for r := range results {
		for _, result := range results[r] {
			var dash dataDashboard
			dataDecodeStrict(t, result.body, &dash)
			ids, err := itemSet(itemList(dash))
			if err != nil {
				t.Errorf("reader %d request %d: %v", result.worker, result.iter, err)
				continue
			}
			if !ids[baseUnit] {
				t.Errorf("reader %d request %d missing base unit %d", result.worker, result.iter, baseUnit)
			}
			for id := range ids {
				if !allowed[id] {
					t.Errorf("reader %d request %d returned unknown item %d", result.worker, result.iter, id)
				}
			}
			if len(ids) > len(allowed) {
				t.Errorf("reader %d request %d returned %d unique items, want at most %d",
					result.worker, result.iter, len(ids), len(allowed))
			}
			checked++
		}
	}
	if checked != readers*readsEach {
		t.Fatalf("checked responses = %d, want %d", checked, readers*readsEach)
	}
	if len(warmAll) == 0 || len(warmApp) == 0 {
		t.Fatal("warm dashboard responses were empty")
	}

	h.Settle()
	final := dataGetDashboard(t, h.URL(), "")
	finalIDs, finalErr := itemSet(itemList(final))
	if finalErr != nil {
		t.Fatalf("final dashboard: %v", finalErr)
	}
	if len(finalIDs) != len(allowed) {
		t.Fatalf("final unique items = %d, want %d (base plus created)", len(finalIDs), len(allowed))
	}
	for id := range allowed {
		if !finalIDs[id] {
			t.Errorf("final dashboard is missing item %d", id)
		}
	}
	for _, entry := range final.Finished {
		if allowed[entry.Item.ID] && entry.Item.ID != 0 {
			t.Errorf("concurrently open item %d appears finished: %+v", entry.Item.ID, entry)
		}
	}
	firstRaw := cacheRawGet(t, allURL)
	secondRaw := cacheRawGet(t, allURL)
	if !bytes.Equal(firstRaw, secondRaw) {
		t.Errorf("final cached response changed between requests")
	}
}

func cacheProjectID(t *testing.T, h *testkit.Harness, name string) int64 {
	t.Helper()
	var id int64
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Raw("SELECT id FROM projects WHERE name = ?", name).Row().Scan(&id)
	})
	if err != nil {
		t.Fatalf("reading project %q: %v", name, err)
	}
	return id
}

func cacheQualityFingerprint(t *testing.T, h *testkit.Harness, project int64, since time.Time) string {
	t.Helper()
	rec := testkit.Resolve[reconcile.Service](h)
	var got string
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		got, readErr = rec.ContentQualityFingerprint(tx, []external.ProjectID{external.ProjectID(project)}, since)
		return readErr
	})
	if err != nil {
		t.Fatalf("ContentQualityFingerprint: %v", err)
	}
	return got
}

// TestReportedContentFingerprintInputs checks the real SQL fingerprint follows
// rules reloads, baseline writes, change sizes, ledger writes and the since
// boundary.
func TestReportedContentFingerprintInputs(t *testing.T) {
	const bothRules = "  - {event: submitted, require: [reason], tell: [assignee]}\n" +
		"  - {event: approved, require: [reason], tell: [owner]}\n"
	const submittedOnly = "  - {event: submitted, require: [reason], tell: [assignee]}\n"
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, bothRules)
	h := reportedNewHarness(t, rules)
	h.Settle()
	h.Register(dataApp)
	h.Settle()

	arch := h.Session(dataApp, "arch-fp")
	eng := h.Session(dataApp, "eng-fp")
	cacheSetBaseline(t, h, 0)
	unit := dataCreateItem(t, arch, map[string]any{"kind": "unit", "title": "fingerprint unit"})
	dataAdvance(t, h, time.Minute)
	submittedAt := h.Clock().Now()
	submitted := reportedRecord(t, eng, "submitted", []int64{unit}, map[string]any{
		"note":   "submitted for fingerprint",
		"reason": "submitted for fingerprint",
	})
	h.Settle()

	project := cacheProjectID(t, h, dataApp)
	since := submittedAt.Add(-30 * 24 * time.Hour)
	base := cacheQualityFingerprint(t, h, project, since)
	if again := cacheQualityFingerprint(t, h, project, since); again != base {
		t.Fatalf("fingerprint changed on repeat: %q -> %q", base, again)
	}

	reportedWriteRules(t, rules, submittedOnly)
	dataAdvance(t, h, time.Minute)
	if got := cacheQualityFingerprint(t, h, project, since); got == base {
		t.Error("rules reload did not change fingerprint")
	}
	reportedWriteRules(t, rules, bothRules)
	dataAdvance(t, h, time.Minute)

	cacheExec(t, h, "DELETE FROM reconcile_positions WHERE name = ? AND project_id = ?", "content", 0)
	if got := cacheQualityFingerprint(t, h, project, since); got == base {
		t.Error("removing the content baseline did not change fingerprint")
	}
	cacheSetBaseline(t, h, 0)
	if got := cacheQualityFingerprint(t, h, project, since); got != base {
		t.Errorf("restoring the content baseline changed fingerprint: %q -> %q", base, got)
	}

	cacheExec(t, h, "UPDATE event_sizes SET state = ?, base = ? WHERE event_id = ?",
		string(ledger.SizeReady), "1111111", submitted)
	ready := cacheQualityFingerprint(t, h, project, since)
	if ready == base {
		t.Error("making a size ready did not change fingerprint")
	}
	cacheExec(t, h, "DELETE FROM event_sizes WHERE event_id = ?", submitted)
	if got := cacheQualityFingerprint(t, h, project, since); got == ready {
		t.Error("deleting a size did not change fingerprint")
	}

	beforeWrite := cacheQualityFingerprint(t, h, project, since)
	reportedRecord(t, arch, "approved", []int64{unit}, map[string]any{
		"note":   "approved for fingerprint",
		"reason": "approved for fingerprint",
	})
	h.Settle()
	if got := cacheQualityFingerprint(t, h, project, since); got == beforeWrite {
		t.Error("ledger write did not change fingerprint")
	}

	atBoundary := cacheQualityFingerprint(t, h, project, submittedAt)
	afterBoundary := cacheQualityFingerprint(t, h, project, submittedAt.Add(time.Second))
	if atBoundary == afterBoundary {
		t.Error("moving since past the earliest candidate event did not change fingerprint")
	}
}

func cacheDirectQuality(t *testing.T, h *testkit.Harness, project string, since time.Time) reconcile.Quality {
	t.Helper()
	id := cacheProjectID(t, h, project)
	rec := testkit.Resolve[reconcile.Service](h)
	var got reconcile.Quality
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		got, readErr = rec.ContentQuality(tx, external.ProjectID(id), since)
		return readErr
	})
	if err != nil {
		t.Fatalf("ContentQuality(%s, %v): %v", project, since, err)
	}
	return got
}

// TestReportedContentRealSQLDeleteAndWorkItems checks ContentQuality on the
// real ledger SQL path: work item counts across withdrawn and reopened events,
// deleting the latest status event, and deleting the plan report event.
func TestReportedContentRealSQLDeleteAndWorkItems(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, "  - {event: approved, require: [reason], tell: [owner]}\n")
	h := reportedNewHarness(t, rules)
	h.Settle()
	h.Register(dataApp)
	h.Settle()

	arch := h.Session(dataApp, "arch-real-sql")
	cacheSetBaseline(t, h, 0)
	unit := dataCreateItem(t, arch, map[string]any{"kind": "unit", "title": "real sql unit"})
	work1 := dataCreateItem(t, arch, map[string]any{
		"kind": "work-item", "title": "real sql work one", "parent": strconv.FormatInt(unit, 10),
	})
	work2 := dataCreateItem(t, arch, map[string]any{
		"kind": "work-item", "title": "real sql work two", "parent": strconv.FormatInt(unit, 10),
	})
	_ = work1
	dataRecord(t, arch, "dispatched", []int64{unit}, map[string]any{
		"assignee": "arch-real-sql",
		"metrics":  reportedMetrics("plan-declared-items", 2),
	})
	h.Settle()

	since := h.Clock().Now().Add(-30 * 24 * time.Hour)
	requireQuality := func(what string, want reconcile.Quality) {
		t.Helper()
		if got := reportedStatFor(t, reportedFetch(t, h.URL(), dataApp), dataApp); got != want {
			t.Errorf("%s dashboard reported_content = %+v, want %+v", what, got, want)
		}
		if got := cacheDirectQuality(t, h, dataApp, since); got != want {
			t.Errorf("%s ContentQuality = %+v, want %+v", what, got, want)
		}
	}
	requireQuality("two starting work items", reconcile.Quality{Required: 1})

	dataRecord(t, arch, "withdrawn", []int64{work2}, map[string]any{"note": "dropped for now"})
	h.Settle()
	requireQuality("withdrawn work item", reconcile.Quality{Required: 1, Mismatched: 1})

	dataRecord(t, arch, "reopened", []int64{work2}, map[string]any{"note": "needed again"})
	h.Settle()
	requireQuality("reopened work item", reconcile.Quality{Required: 1})

	dataRecord(t, arch, "withdrawn", []int64{work2}, map[string]any{"note": "dropped again"})
	h.Settle()
	requireQuality("withdrawn again", reconcile.Quality{Required: 1, Mismatched: 1})

	var latestWithdrawn int64
	for _, event := range dataShowItem(t, arch, work2).Events {
		if event.Event == string(ledger.EventWithdrawn) {
			latestWithdrawn = event.ID
		}
	}
	if latestWithdrawn == 0 {
		t.Fatal("work item 2 has no withdrawn event to delete")
	}
	dataDoJSON(t, arch, "ledger.delete", map[string]any{
		"event": latestWithdrawn, "reason": "withdrawal recorded by mistake",
	}, nil)
	h.Settle()
	requireQuality("after deleting latest withdrawal", reconcile.Quality{Required: 1})

	var dispatchedID int64
	for _, event := range dataShowItem(t, arch, unit).Events {
		if event.Event == string(ledger.EventDispatched) {
			dispatchedID = event.ID
		}
	}
	if dispatchedID == 0 {
		t.Fatal("unit has no dispatched event to delete")
	}
	dataDoJSON(t, arch, "ledger.delete", map[string]any{
		"event": dispatchedID, "reason": "plan report recorded by mistake",
	}, nil)
	h.Settle()
	requireQuality("after deleting plan report", reconcile.Quality{})
}

// TestReportedContentCacheConcurrentInvalidation checks concurrent dashboard
// reads stay consistent while the fingerprint and stats cache are refreshed.
func TestReportedContentCacheConcurrentInvalidation(t *testing.T) {
	const rulesText = "  - {event: submitted, require: [reason], tell: [assignee]}\n"
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, rulesText)
	h := reportedNewHarness(t, rules)
	h.Settle()
	h.Register(dataApp)
	h.Settle()

	arch := h.Session(dataApp, "arch-conc-fp")
	eng := h.Session(dataApp, "eng-conc-fp")
	cacheSetBaseline(t, h, 0)
	unit := dataCreateItem(t, arch, map[string]any{"kind": "unit", "title": "concurrent fingerprint unit"})
	dataAdvance(t, h, time.Minute)
	reportedRecord(t, eng, "submitted", []int64{unit}, map[string]any{
		"note":   "submitted for concurrent cache",
		"reason": "submitted for concurrent cache",
	})
	h.Settle()
	want := cacheRawGet(t, h.URL()+"/api/v1/dashboard")

	cacheExec(t, h, "UPDATE event_sizes SET state = ? WHERE event_id = (SELECT MAX(id) FROM events WHERE event = ?)",
		string(ledger.SizeReady), string(ledger.EventSubmitted))
	updated := cacheRawGet(t, h.URL()+"/api/v1/dashboard")
	if bytes.Equal(updated, want) {
		t.Fatal("size change did not update dashboard response")
	}

	const workers = 8
	const iterations = 8
	errs := make(chan error, workers*iterations)
	results := make([][][]byte, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				resp, err := http.Get(h.URL() + "/api/v1/dashboard")
				if err != nil {
					errs <- err
					return
				}
				body, readErr := io.ReadAll(resp.Body)
				closeErr := resp.Body.Close()
				if combined := errors.Join(readErr, closeErr); combined != nil {
					errs <- combined
					return
				}
				if resp.StatusCode != http.StatusOK {
					errs <- fmt.Errorf("status %d", resp.StatusCode)
					return
				}
				results[w] = append(results[w], body)
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for w := range results {
		for i, body := range results[w] {
			if !bytes.Equal(body, updated) {
				t.Errorf("worker %d request %d differs from updated response", w, i)
				return
			}
		}
	}

	writeErrs := make(chan error, 1)
	go func() {
		writeErrs <- dbtx.Write(t.Context(), h.DB(), func(tx *gorm.DB) error {
			return tx.Exec(
				"DELETE FROM event_sizes WHERE event_id = (SELECT MAX(id) FROM events WHERE event = ?)",
				string(ledger.EventSubmitted),
			).Error
		})
	}()
	concurrentErrs := make(chan error, workers*iterations)
	concurrent := make([][][]byte, workers)
	wg = sync.WaitGroup{}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				resp, err := http.Get(h.URL() + "/api/v1/dashboard")
				if err != nil {
					concurrentErrs <- err
					return
				}
				body, readErr := io.ReadAll(resp.Body)
				closeErr := resp.Body.Close()
				if combined := errors.Join(readErr, closeErr); combined != nil {
					concurrentErrs <- combined
					return
				}
				if resp.StatusCode != http.StatusOK {
					concurrentErrs <- fmt.Errorf("status %d", resp.StatusCode)
					return
				}
				concurrent[w] = append(concurrent[w], body)
			}
		}(w)
	}
	wg.Wait()
	if err := <-writeErrs; err != nil {
		t.Fatalf("concurrent size write: %v", err)
	}
	close(concurrentErrs)
	for err := range concurrentErrs {
		t.Fatal(err)
	}
	afterSizeDelete := cacheRawGet(t, h.URL()+"/api/v1/dashboard")
	if bytes.Equal(afterSizeDelete, updated) {
		t.Fatal("concurrent size delete did not change dashboard response")
	}
	for w := range concurrent {
		for i, body := range concurrent[w] {
			if !bytes.Equal(body, updated) && !bytes.Equal(body, afterSizeDelete) {
				t.Errorf("concurrent worker %d request %d returned neither before nor after response: %s", w, i, body)
				return
			}
		}
	}
}

// statsWindowCount is the number of Stats windows (1, 7 and 30 days), each of
// which runs its own quality query on a cache miss.
const statsWindowCount = 3

// TestReportedContentQueryFailureDoesNotCache checks a query failure during
// ContentQuality is not cached as zero quality and the next request corrects it.
func TestReportedContentQueryFailureDoesNotCache(t *testing.T) {
	const rulesText = "  - {event: submitted, require: [reason], tell: [assignee]}\n"
	rules := filepath.Join(t.TempDir(), "rules.yaml")
	reportedWriteRules(t, rules, rulesText)
	h := reportedNewHarness(t, rules)
	h.Settle()
	h.Register(dataApp)
	h.Settle()

	arch := h.Session(dataApp, "arch-fail-cache")
	eng := h.Session(dataApp, "eng-fail-cache")
	cacheSetBaseline(t, h, 0)
	unit := dataCreateItem(t, arch, map[string]any{"kind": "unit", "title": "failure cache unit"})
	dataAdvance(t, h, time.Minute)
	submitted := reportedRecord(t, eng, "submitted", []int64{unit}, map[string]any{
		"note": "submitted without reason",
	})
	reportedCorrect(t, arch, submitted, map[string]any{"reason": "corrected reason"})
	h.Settle()

	const callbackName = "l2-fail-second-corrections"
	serviceDB := testkit.Resolve[speeddb.Database](h).DB()
	var mu sync.Mutex
	corrections := 0
	sentinel := errors.New("injected corrections failure")
	dbtest.TemporaryCallback(t, serviceDB.Callback().Query().Before("gorm:query"), callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "corrections" {
			return
		}
		mu.Lock()
		corrections++
		n := corrections
		mu.Unlock()
		if n == 2 {
			tx.AddError(sentinel)
		}
	})

	target := h.URL() + "/api/v1/dashboard?project=example%2Fapp"
	resp, err := http.Get(target)
	if err != nil {
		t.Fatalf("first GET %s: %v", target, err)
	}
	failedBody, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if combined := errors.Join(readErr, closeErr); combined != nil {
		t.Fatalf("first GET body: %v", combined)
	}
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("first GET status = %d, want 500: %s", resp.StatusCode, failedBody)
	}
	mu.Lock()
	if corrections != 2 {
		t.Fatalf("first GET corrections queries = %d, want 2", corrections)
	}
	mu.Unlock()

	want := reconcile.Quality{Required: 1, Corrected: 1}
	reply := reportedFetch(t, h.URL(), dataApp)
	if got := reportedStatFor(t, reply, dataApp); got != want {
		t.Fatalf("after failure reported_content = %+v, want %+v", got, want)
	}
	mu.Lock()
	if want := 2 + 1 + statsWindowCount; corrections != want {
		t.Fatalf("successful miss corrections queries = %d, want %d (fingerprint, one quality query per window, and no repeated fingerprint)", corrections, want)
	}
	beforeCached := corrections
	mu.Unlock()
	cached := reportedFetch(t, h.URL(), dataApp)
	if got := reportedStatFor(t, cached, dataApp); got != want {
		t.Errorf("cached reported_content = %+v, want %+v", got, want)
	}
	mu.Lock()
	afterCached := corrections
	mu.Unlock()
	if afterCached-beforeCached != 1 {
		t.Errorf("cached request ran %d corrections queries, want 1 fingerprint query only", afterCached-beforeCached)
	}
}
