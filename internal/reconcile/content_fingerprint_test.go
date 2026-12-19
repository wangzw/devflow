package reconcile

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func newFingerprintFixture(t *testing.T, now time.Time) *qualityFixture {
	t.Helper()
	db := dbtest.Open(t, Module(Options{}), standInNoticeTableModule(t))
	if err := db.Exec(`CREATE TABLE events (
    id INTEGER PRIMARY KEY,
    item_id INTEGER NOT NULL,
    at DATETIME NOT NULL,
    deleted_at DATETIME
)`).Error; err != nil {
		t.Fatalf("creating events table: %v", err)
	}
	check := newCheckFixtureOnDB(t, db, now, Options{})
	ql := &qualityLedger{fakeLedger: check.led, deleted: make(map[ledger.EventID]bool)}
	check.svc.ledger = ql
	return &qualityFixture{checkFixture: check, ql: ql}
}

func fingerprintInsertEvent(t *testing.T, db *gorm.DB, id ledger.EventID, at time.Time, deleted bool) {
	t.Helper()
	var deletedAt any
	if deleted {
		deletedAt = at.Add(time.Hour)
	}
	if err := db.Exec(
		"INSERT INTO events (id, item_id, at, deleted_at) VALUES (?, ?, ?, ?)",
		int64(id), int64(1), at.UTC(), deletedAt,
	).Error; err != nil {
		t.Fatalf("inserting event %d: %v", id, err)
	}
}

func fingerprintSetBaseline(t *testing.T, db *gorm.DB, baseline ledger.EventID) {
	t.Helper()
	if err := db.Exec(
		"INSERT INTO reconcile_positions (name, project_id, seq) VALUES ('content', 0, ?) "+
			"ON CONFLICT(name, project_id) DO UPDATE SET seq = excluded.seq",
		int64(baseline),
	).Error; err != nil {
		t.Fatalf("setting content baseline %d: %v", baseline, err)
	}
}

func fingerprintGet(t *testing.T, f *qualityFixture, projects []external.ProjectID, since time.Time) string {
	t.Helper()
	var got string
	err := dbtx.Read(context.Background(), f.db, func(tx *gorm.DB) error {
		var readErr error
		got, readErr = f.svc.ContentQualityFingerprint(tx, projects, since)
		return readErr
	})
	if err != nil {
		t.Fatalf("ContentQualityFingerprint(%v, %v): %v", projects, since, err)
	}
	return got
}

func fingerprintAssertChanged(t *testing.T, what, before, after string) {
	t.Helper()
	if before == after {
		t.Errorf("%s did not change fingerprint: %q", what, before)
	}
}

func fingerprintAssertSame(t *testing.T, what, before, after string) {
	t.Helper()
	if before != after {
		t.Errorf("%s changed fingerprint: %q -> %q", what, before, after)
	}
}

// TestContentQualityFingerprintInputs checks that the fingerprint covers every
// ContentQuality input and is stable when they do not change.
func TestContentQualityFingerprintInputs(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	t0 := now.Add(-2 * time.Hour)
	t1 := now.Add(-time.Hour)
	since := now.Add(-3 * time.Hour)
	f := newFingerprintFixture(t, now)
	f.setRules(&rules.Rules{Content: []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}})
	fingerprintSetBaseline(t, f.db, 0)
	fingerprintInsertEvent(t, f.db, 10, t0, false)
	fingerprintInsertEvent(t, f.db, 11, t1, false)
	f.led.putItem(ledger.Item{ID: 100, Project: 1, Kind: ledger.KindUnit})
	f.led.putEvents(100,
		ledger.EventRecord{ID: 20, Item: 100, Event: ledger.EventSubmitted, At: t1, By: 1},
	)
	f.led.putSize(20, qualityReadySize(5, 0, 0))
	f.led.putChanges(ledger.Change{Seq: 1})
	const project1, project2 = external.ProjectID(1), external.ProjectID(2)
	projects := []external.ProjectID{project1, project2}

	base := fingerprintGet(t, f, projects, since)
	fingerprintAssertSame(t, "repeat", base, fingerprintGet(t, f, projects, since))
	if got := f.callCount("ContentSnapshot"); got != 0 {
		t.Errorf("fingerprint called ContentSnapshot %d times, want 0", got)
	}
	if got := f.callCount("WorkItemCounts"); got != 0 {
		t.Errorf("fingerprint called WorkItemCounts %d times, want 0", got)
	}
	if got := f.callCount("SizeOfMany"); got != 0 {
		t.Errorf("fingerprint called SizeOfMany %d times, want 0", got)
	}

	f.led.putChanges(ledger.Change{Seq: 2})
	cur := fingerprintGet(t, f, projects, since)
	fingerprintAssertChanged(t, "ledger sequence", base, cur)

	f.setRules(&rules.Rules{Content: []rules.Content{
		{Event: ledger.EventSubmitted, Require: []string{"reason"}},
		{Event: ledger.EventApproved, Require: []string{"reason"}},
	}})
	next := fingerprintGet(t, f, projects, since)
	fingerprintAssertChanged(t, "rules snapshot", cur, next)
	f.setRules(&rules.Rules{Content: []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}})
	fingerprintAssertSame(t, "rules restore", cur, fingerprintGet(t, f, projects, since))

	fingerprintSetBaseline(t, f.db, 10)
	next = fingerprintGet(t, f, projects, since)
	fingerprintAssertChanged(t, "content baseline", cur, next)
	fingerprintSetBaseline(t, f.db, 0)
	fingerprintAssertSame(t, "baseline restore", cur, fingerprintGet(t, f, projects, since))

	f.led.putSize(20, qualityReadySize(7, 0, 0))
	next = fingerprintGet(t, f, projects, since)
	fingerprintAssertChanged(t, "size values", cur, next)
	f.led.removeSize(20)
	sizeDeleted := fingerprintGet(t, f, projects, since)
	fingerprintAssertChanged(t, "size deletion", next, sizeDeleted)
	f.led.putSize(20, qualityReadySize(7, 0, 0))
	fingerprintAssertSame(t, "size restore", next, fingerprintGet(t, f, projects, since))
	f.led.putSize(20, ledger.Size{State: ledger.SizePending})
	sizeState := fingerprintGet(t, f, projects, since)
	fingerprintAssertChanged(t, "size state", next, sizeState)

	f.ql.corrections = append(f.ql.corrections, qualityCorrection{project: project1, at: t1})
	withCorrection := fingerprintGet(t, f, projects, since)
	fingerprintAssertChanged(t, "corrections", sizeState, withCorrection)
	fingerprintAssertChanged(t, "correction leaves window", withCorrection,
		fingerprintGet(t, f, projects, since.Add(2*time.Hour)))
	project2Before := fingerprintGet(t, f, []external.ProjectID{project2}, since)
	f.ql.corrections = append(f.ql.corrections, qualityCorrection{project: project2, at: t1})
	fingerprintAssertChanged(t, "correction in other project", project2Before,
		fingerprintGet(t, f, []external.ProjectID{project2}, since))
}

// TestContentQualityFingerprintWindow checks the since boundary, deleted
// events, cache refresh after ledger changes, and independence from findings.
func TestContentQualityFingerprintWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	t0 := now.Add(-3 * time.Hour)
	t1 := now.Add(-2 * time.Hour)
	since := now.Add(-4 * time.Hour)
	f := newFingerprintFixture(t, now)
	f.setRules(&rules.Rules{Content: []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}})
	fingerprintSetBaseline(t, f.db, 0)
	fingerprintInsertEvent(t, f.db, 10, t0, false)
	fingerprintInsertEvent(t, f.db, 11, t1, false)
	f.led.putChanges(ledger.Change{Seq: 1})
	projects := []external.ProjectID{1}

	first := fingerprintGet(t, f, projects, since)
	fingerprintAssertChanged(t, "since past first event", first,
		fingerprintGet(t, f, projects, t0.Add(time.Second)))
	fingerprintAssertChanged(t, "since past all events", first,
		fingerprintGet(t, f, projects, t1.Add(time.Second)))

	fingerprintInsertEvent(t, f.db, 5, t0.Add(-30*time.Minute), false)
	f.led.putChanges(ledger.Change{Seq: 2})
	added := fingerprintGet(t, f, projects, since)
	fingerprintAssertChanged(t, "earlier event added", first, added)

	fingerprintInsertEvent(t, f.db, 6, t0.Add(-time.Hour), true)
	// Move since earlier so the cached boundary is recomputed and proves the
	// deleted event at the earlier time is skipped.
	fingerprintAssertSame(t, "deleted event ignored", added, fingerprintGet(t, f, projects, since.Add(-time.Hour)))
}

// TestContentQualityFingerprintEmptyInputs checks the fingerprint when no
// content rules or baseline exist and when queries fail.
func TestContentQualityFingerprintEmptyInputs(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	f := newFingerprintFixture(t, now)
	f.led.putChanges(ledger.Change{Seq: 9})
	fingerprintSetBaseline(t, f.db, 0)
	fingerprintInsertEvent(t, f.db, 1, now.Add(-30*time.Minute), false)

	withoutRules := fingerprintGet(t, f, []external.ProjectID{1}, since)
	f.setRules(&rules.Rules{Content: []rules.Content{}})
	withRules := fingerprintGet(t, f, []external.ProjectID{1}, since)
	fingerprintAssertChanged(t, "rules section added", withoutRules, withRules)

	f.setRules(&rules.Rules{})
	fingerprintAssertSame(t, "rules without content", withoutRules, fingerprintGet(t, f, []external.ProjectID{1}, since))

	f.ql.corrections = append(f.ql.corrections, qualityCorrection{project: 1, at: now})
	fingerprintAssertChanged(t, "corrections without content rules", withoutRules,
		fingerprintGet(t, f, []external.ProjectID{1}, since))

	t.Run("baseline absent", func(t *testing.T) {
		sub := newFingerprintFixture(t, now)
		sub.setRules(&rules.Rules{Content: []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}})
		fingerprintInsertEvent(t, sub.db, 1, now.Add(-30*time.Minute), false)
		absent := fingerprintGet(t, sub, []external.ProjectID{1}, since)
		fingerprintSetBaseline(t, sub.db, 0)
		fingerprintAssertChanged(t, "baseline added", absent, fingerprintGet(t, sub, []external.ProjectID{1}, since))
	})

	t.Run("last sequence failure", func(t *testing.T) {
		sentinel := errors.New("sequence failed")
		f.led.failOn("LastSeq", sentinel)
		_, err := f.svc.ContentQualityFingerprint(f.db, []external.ProjectID{1}, since)
		if !errors.Is(err, sentinel) {
			t.Fatalf("ContentQualityFingerprint error = %v, want %v", err, sentinel)
		}
	})

	t.Run("context canceled", func(t *testing.T) {
		f := newFingerprintFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}})
		fingerprintSetBaseline(t, f.db, 0)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := f.svc.ContentQualityFingerprint(f.db.WithContext(ctx), []external.ProjectID{1}, since); !errors.Is(err, context.Canceled) {
			t.Fatalf("ContentQualityFingerprint error = %v, want context canceled", err)
		}
	})
}

// TestContentQualityFingerprintSizeScope checks that an empty window skips
// change sizes and that a non-empty window passes the content baseline.
func TestContentQualityFingerprintSizeScope(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	f := newFingerprintFixture(t, now)
	f.setRules(&rules.Rules{Content: []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}})
	fingerprintSetBaseline(t, f.db, 0)
	fingerprintInsertEvent(t, f.db, 10, now.Add(-2*time.Hour), false)
	f.led.putItem(ledger.Item{ID: 100, Project: 1, Kind: ledger.KindUnit})
	f.led.putEvents(100,
		ledger.EventRecord{ID: 20, Item: 100, Event: ledger.EventSubmitted, At: now.Add(-2 * time.Hour), By: 1},
	)
	f.led.putSize(20, qualityReadySize(5, 0, 0))
	f.led.putChanges(ledger.Change{Seq: 1})
	projects := []external.ProjectID{1}

	emptyWindow := fingerprintGet(t, f, projects, now.Add(-time.Hour))
	if got := f.callCount("SizeFingerprint"); got != 0 {
		t.Errorf("empty window called SizeFingerprint %d times, want 0", got)
	}
	withWindow := fingerprintGet(t, f, projects, now.Add(-3*time.Hour))
	fingerprintAssertChanged(t, "candidate window entry", emptyWindow, withWindow)
	if got := f.callCount("SizeFingerprint"); got != 1 {
		t.Fatalf("non-empty window called SizeFingerprint %d times, want 1", got)
	}
	calls := f.methods("SizeFingerprint")
	if calls[0].AfterEvent != 0 {
		t.Errorf("SizeFingerprint baseline = %d, want 0", calls[0].AfterEvent)
	}

	fingerprintSetBaseline(t, f.db, 10)
	fingerprintInsertEvent(t, f.db, 11, now.Add(-30*time.Minute), false)
	fingerprintGet(t, f, projects, now.Add(-time.Hour))
	calls = f.methods("SizeFingerprint")
	if len(calls) != 2 || calls[1].AfterEvent != 10 {
		t.Errorf("SizeFingerprint calls = %+v, want second call with baseline 10", calls)
	}
}

// TestContentQualityFingerprintQueryErrors checks ledger query failures are
// returned instead of producing a fingerprint with missing inputs.
func TestContentQualityFingerprintQueryErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	newFixture := func(t *testing.T) *qualityFixture {
		t.Helper()
		f := newFingerprintFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}})
		fingerprintSetBaseline(t, f.db, 0)
		fingerprintInsertEvent(t, f.db, 10, now.Add(-30*time.Minute), false)
		f.led.putItem(ledger.Item{ID: 100, Project: 1, Kind: ledger.KindUnit})
		f.led.putEvents(100,
			ledger.EventRecord{ID: 20, Item: 100, Event: ledger.EventSubmitted, At: now.Add(-30 * time.Minute), By: 1},
		)
		f.led.putSize(20, qualityReadySize(5, 0, 0))
		f.led.putChanges(ledger.Change{Seq: 1})
		return f
	}

	t.Run("corrections failure", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		sentinel := errors.New("corrections failed")
		f.led.failOn("Corrections", sentinel)
		if _, err := f.svc.ContentQualityFingerprint(f.db, []external.ProjectID{1}, since); !errors.Is(err, sentinel) {
			t.Fatalf("ContentQualityFingerprint error = %v, want %v", err, sentinel)
		}
	})

	t.Run("size fingerprint failure", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		sentinel := errors.New("size fingerprint failed")
		f.led.failOn("SizeFingerprint", sentinel)
		if _, err := f.svc.ContentQualityFingerprint(f.db, []external.ProjectID{1}, since); !errors.Is(err, sentinel) {
			t.Fatalf("ContentQualityFingerprint error = %v, want %v", err, sentinel)
		}
	})
}

// TestContentQualityRulesVersion checks the rules-only fingerprint used to
// recheck a read without repeating ledger queries.
func TestContentQualityRulesVersion(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	f := newFingerprintFixture(t, now)
	none := f.svc.ContentQualityRulesVersion()
	f.setRules(&rules.Rules{Content: []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}})
	content := f.svc.ContentQualityRulesVersion()
	if content == none {
		t.Fatalf("content rules version = %q, want distinct from %q", content, none)
	}
	if again := f.svc.ContentQualityRulesVersion(); again != content {
		t.Errorf("rules version changed on repeat: %q -> %q", content, again)
	}
	f.setRules(&rules.Rules{})
	if got := f.svc.ContentQualityRulesVersion(); got != none {
		t.Errorf("rules without content version = %q, want %q", got, none)
	}
}

// TestContentQualityFingerprintLimits checks that adding, changing or removing Limits changes the content quality fingerprint while Limits without Content leaves the rules version none.
func TestContentQualityFingerprintLimits(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	since := now.Add(-2 * time.Hour)
	projects := []external.ProjectID{1}
	f := newFingerprintFixture(t, now)
	fingerprintSetBaseline(t, f.db, 0)
	fingerprintInsertEvent(t, f.db, 10, now.Add(-3*time.Hour), false)
	f.led.putChanges(ledger.Change{Seq: 1})

	measure := func(r *rules.Rules) (string, string) {
		f.setRules(r)
		return f.svc.ContentQualityRulesVersion(), fingerprintGet(t, f, projects, since)
	}

	content := []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}
	contentOnly := &rules.Rules{Content: content}
	oneLimit := &rules.Rules{
		Content: content,
		Limits:  []rules.SizeLimit{{Limit: rules.LimitPlanWorkItems, Max: 7}},
	}
	twoLimits := &rules.Rules{
		Content: content,
		Limits: []rules.SizeLimit{
			{Limit: rules.LimitPlanWorkItems, Max: 7},
			{Limit: rules.LimitSubmittedCodeLines, Max: 3000},
		},
	}
	changedMax := &rules.Rules{
		Content: content,
		Limits: []rules.SizeLimit{
			{Limit: rules.LimitPlanWorkItems, Max: 8},
			{Limit: rules.LimitSubmittedCodeLines, Max: 3000},
		},
	}

	version, fp := measure(contentOnly)
	addedVersion, addedFP := measure(oneLimit)
	if addedVersion == version {
		t.Errorf("added Limits left rules version unchanged: %q", addedVersion)
	}
	fingerprintAssertChanged(t, "added Limits", fp, addedFP)

	extraVersion, extraFP := measure(twoLimits)
	if extraVersion == addedVersion {
		t.Errorf("extra Limits rule left rules version unchanged: %q", extraVersion)
	}
	fingerprintAssertChanged(t, "extra Limits rule", addedFP, extraFP)

	changedVersion, changedFP := measure(changedMax)
	if changedVersion == extraVersion {
		t.Errorf("changed Limits max left rules version unchanged: %q", changedVersion)
	}
	fingerprintAssertChanged(t, "changed Limits max", extraFP, changedFP)

	removedVersion, removedFP := measure(contentOnly)
	if removedVersion != version {
		t.Errorf("removed Limits rules version = %q, want %q", removedVersion, version)
	}
	fingerprintAssertSame(t, "removed Limits restore", fp, removedFP)
	if removedVersion == changedVersion {
		t.Errorf("removing Limits left rules version unchanged: %q", removedVersion)
	}
	fingerprintAssertChanged(t, "removed Limits", changedFP, removedFP)

	emptyVersion, emptyFP := measure(&rules.Rules{})
	limitsOnly := &rules.Rules{Limits: []rules.SizeLimit{{Limit: rules.LimitPlanWorkItems, Max: 7}}}
	limitsVersion, limitsFP := measure(limitsOnly)
	if emptyVersion != "none" || limitsVersion != "none" {
		t.Errorf("rules versions without Content = %q and %q, want none", emptyVersion, limitsVersion)
	}
	fingerprintAssertSame(t, "Limits without Content", emptyFP, limitsFP)
}

// TestContentQualityFingerprintConcurrent checks concurrent fingerprint reads
// and window boundary refreshes stay race-free and consistent.
func TestContentQualityFingerprintConcurrent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	f := newFingerprintFixture(t, now)
	f.setRules(&rules.Rules{Content: []rules.Content{{Event: ledger.EventSubmitted, Require: []string{"reason"}}}})
	fingerprintSetBaseline(t, f.db, 0)
	t0 := now.Add(-3 * time.Hour)
	fingerprintInsertEvent(t, f.db, 1, t0, false)
	fingerprintInsertEvent(t, f.db, 2, t0.Add(time.Hour), false)
	f.led.putChanges(ledger.Change{Seq: 1})

	want := fingerprintGet(t, f, []external.ProjectID{1}, t0.Add(-time.Hour))
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			since := t0.Add(-time.Hour)
			if i%2 == 1 {
				since = t0.Add(30 * time.Minute)
			}
			var got string
			err := dbtx.Read(context.Background(), f.db, func(tx *gorm.DB) error {
				var readErr error
				got, readErr = f.svc.ContentQualityFingerprint(tx, []external.ProjectID{1}, since)
				return readErr
			})
			if err != nil {
				errs <- err
				return
			}
			if got == "" {
				errs <- errors.New("empty fingerprint")
				return
			}
			if since.Equal(t0.Add(-time.Hour)) && got != want {
				errs <- fmt.Errorf("concurrent fingerprint = %q, want %q", got, want)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
