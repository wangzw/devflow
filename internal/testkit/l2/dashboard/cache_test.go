package dashboard

import (
	"bytes"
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

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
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

// TestDashboardConcurrentRequests checks that concurrent cold and cached
// dashboard requests return identical responses for all projects and for one
// selected project.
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

	allURL := h.URL() + "/api/v1/dashboard"
	appURL := allURL + "?project=" + dataApp
	round := func(label string, cold bool) {
		t.Helper()
		var wantAll, wantApp []byte
		if !cold {
			wantAll = cacheRawGet(t, allURL)
			wantApp = cacheRawGet(t, appURL)
		}
		const workers = 8
		const iterations = 8
		results := make([][][]byte, workers)
		errs := make(chan error, workers*iterations)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < iterations; i++ {
					target := allURL
					if (w+i)%2 == 1 {
						target = appURL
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
		if cold {
			wantAll = results[0][0]
			wantApp = results[0][1]
		}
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
	round("cold", true)
	round("warm", false)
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
}
