package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type qualityCorrection struct {
	project external.ProjectID
	at      time.Time
}

type qualityCorrectionCall struct {
	tx      *gorm.DB
	project external.ProjectID
	since   time.Time
}

type qualityLedger struct {
	*fakeLedger
	deleted         map[ledger.EventID]bool
	corrections     []qualityCorrection
	correctionCalls []qualityCorrectionCall
}

func (q *qualityLedger) EventsSince(tx *gorm.DB, project external.ProjectID, events []ledger.Event, since time.Time) ([]ledger.EventRecord, error) {
	all, err := q.fakeLedger.EventsSince(tx, project, events, since)
	if err != nil {
		return nil, err
	}
	if len(q.deleted) == 0 {
		return all, nil
	}
	out := make([]ledger.EventRecord, 0, len(all))
	for _, event := range all {
		if !q.deleted[event.ID] {
			out = append(out, event)
		}
	}
	return out, nil
}

func (q *qualityLedger) ContentSnapshot(tx *gorm.DB, project external.ProjectID, after ledger.EventID) ([]ledger.Item, map[ledger.ItemID][]ledger.EventRecord, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.calls = append(q.calls, ledgerStandInCall{Method: "ContentSnapshot", Tx: tx, Project: project, AfterEvent: after})
	if err := q.failure("ContentSnapshot"); err != nil {
		return nil, nil, err
	}
	return q.contentSnapshotLocked(project, after, q.deleted)
}

func (q *qualityLedger) Corrections(tx *gorm.DB, project external.ProjectID, since time.Time) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.correctionCalls = append(q.correctionCalls, qualityCorrectionCall{tx: tx, project: project, since: since})
	if err := q.failure("Corrections"); err != nil {
		return 0, err
	}
	count := 0
	for _, correction := range q.corrections {
		if correction.project != project {
			continue
		}
		if !since.IsZero() && correction.at.Before(since) {
			continue
		}
		count++
	}
	return count, nil
}

func (q *qualityLedger) SizeFingerprint(tx *gorm.DB, project external.ProjectID, after ledger.EventID) (string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.calls = append(q.calls, ledgerStandInCall{
		Method: "SizeFingerprint", Tx: tx, Project: project, AfterEvent: after,
	})
	if err := q.failure("SizeFingerprint"); err != nil {
		return "", err
	}
	return q.sizeFingerprintLocked(project, after, q.deleted), nil
}

func (q *qualityLedger) SizeFingerprints(tx *gorm.DB, projects []external.ProjectID, after ledger.EventID) (map[external.ProjectID]string, error) {
	out := make(map[external.ProjectID]string, len(projects))
	for _, project := range projects {
		got, err := q.SizeFingerprint(tx, project, after)
		if err != nil {
			return nil, err
		}
		out[project] = got
	}
	return out, nil
}

type qualityFixture struct {
	*checkFixture
	ql *qualityLedger
}

func newQualityFixture(t *testing.T, now time.Time) *qualityFixture {
	t.Helper()
	f := newCheckFixture(t, now, Options{})
	ql := &qualityLedger{fakeLedger: f.led, deleted: make(map[ledger.EventID]bool)}
	f.svc.ledger = ql
	return &qualityFixture{checkFixture: f, ql: ql}
}

func (f *qualityFixture) setRules(r *rules.Rules) {
	f.svc.setActiveRules(r)
}

func (f *qualityFixture) setBaseline(t *testing.T, baseline ledger.EventID) {
	t.Helper()
	if err := writeContentBaseline(f.db, baseline); err != nil {
		t.Fatalf("write content baseline %d: %v", baseline, err)
	}
}

func (f *qualityFixture) putItem(it ledger.Item) {
	if it.Project == 0 {
		it.Project = 1
	}
	f.led.putItem(it)
}

func (f *qualityFixture) putEvents(item ledger.ItemID, events ...ledger.EventRecord) {
	for i := range events {
		if events[i].Item == 0 {
			events[i].Item = item
		}
	}
	f.led.putEvents(item, events...)
}

func (f *qualityFixture) putSize(event ledger.EventID, size ledger.Size) {
	f.led.putSize(event, size)
}

func (f *qualityFixture) quality(t *testing.T, project external.ProjectID, since time.Time) Quality {
	t.Helper()
	got, err := f.svc.ContentQuality(f.db, project, since)
	if err != nil {
		t.Fatalf("ContentQuality(project %d, since %v): %v", project, since, err)
	}
	return got
}

func (f *qualityFixture) methods(method string) []ledgerStandInCall {
	f.led.mu.Lock()
	defer f.led.mu.Unlock()
	var out []ledgerStandInCall
	for _, call := range f.led.calls {
		if call.Method == method {
			out = append(out, call)
		}
	}
	return out
}

func (f *qualityFixture) callCount(method string) int {
	return len(f.methods(method))
}

func qualityWant(t *testing.T, label string, got, want Quality) {
	t.Helper()
	if got != want {
		t.Errorf("%s quality = %+v, want %+v", label, got, want)
	}
}

func qualityReadySize(added, deleted int, foreign ledger.ItemID) ledger.Size {
	return ledger.Size{
		State:       ledger.SizeReady,
		Code:        external.Lines{Added: added, Deleted: deleted},
		ForeignItem: foreign,
	}
}

// TestContentQualityZeroValues checks zero figures without active rules, a
// content section or a content baseline, while corrections are still counted.
func TestContentQualityZeroValues(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	contentRule := &rules.Rules{Content: []rules.Content{{
		Event:   ledger.EventSubmitted,
		Require: []string{"reason"},
		Tell:    []rules.Role{rules.RoleOwner},
	}}}

	t.Run("no active rules", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.ql.corrections = []qualityCorrection{{project: 1, at: since}}
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "no active rules", got, Quality{Corrected: 1})
		for _, method := range []string{"List", "EventsSince", "SizeOf"} {
			if n := f.callCount(method); n != 0 {
				t.Errorf("%s calls without active rules = %d, want 0", method, n)
			}
		}
		if len(f.ql.correctionCalls) != 1 {
			t.Fatalf("Corrections calls = %d, want 1", len(f.ql.correctionCalls))
		}
		call := f.ql.correctionCalls[0]
		if call.tx != f.db || call.project != 1 || !call.since.Equal(since) {
			t.Errorf("Corrections call = %+v, want project 1 since %v", call, since)
		}
	})

	t.Run("rules without content section", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(checkEmptyRules(t))
		f.ql.corrections = []qualityCorrection{{project: 1, at: since}}
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "rules without content", got, Quality{Corrected: 1})
		for _, method := range []string{"List", "EventsSince", "SizeOf"} {
			if n := f.callCount(method); n != 0 {
				t.Errorf("%s calls without content section = %d, want 0", method, n)
			}
		}
	})

	t.Run("no content baseline", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(contentRule)
		f.ql.corrections = []qualityCorrection{{project: 1, at: since}}
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "no content baseline", got, Quality{Corrected: 1})
		for _, method := range []string{"List", "EventsSince", "SizeOf"} {
			if n := f.callCount(method); n != 0 {
				t.Errorf("%s calls without baseline = %d, want 0", method, n)
			}
		}
		if _, ok := cpBaselinePosition(t, f.db); ok {
			t.Error("ContentQuality wrote a content baseline row")
		}
	})

	t.Run("empty content section", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{}})
		f.setBaseline(t, 5)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindTask, Status: ledger.EventCreated})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventCreated, By: 1, At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "empty content section", got, Quality{})
		snapshots := f.methods("ContentSnapshot")
		if len(snapshots) != 1 || snapshots[0].Tx != f.db || snapshots[0].Project != 1 || snapshots[0].AfterEvent != 5 {
			t.Errorf("ContentSnapshot calls with empty content = %+v, want one on caller transaction for project 1 after 5", snapshots)
		}
		for _, method := range []string{"List", "EventsSince", "SizeOf", "SizeOfMany", "WorkItemCounts"} {
			if n := f.callCount(method); n != 0 {
				t.Errorf("%s calls with empty content = %d, want 0", method, n)
			}
		}
	})
}

// TestContentQualityMissing checks missing reported content denominators,
// exemptions, service events, deleted events and window boundaries.
func TestContentQualityMissing(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)

	t.Run("each required item counts", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{{
			Event:   ledger.EventSubmitted,
			Require: []string{"reason", "causes", "base"},
			Tell:    []rules.Role{rules.RoleOwner},
		}}})
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, Commit: "abc", At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "missing all", got, Quality{Required: 3, Missing: 3})
	})

	t.Run("present items satisfy the denominator", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{{
			Event:   ledger.EventSubmitted,
			Require: []string{"reason", "causes", "base"},
			Tell:    []rules.Role{rules.RoleOwner},
		}}})
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{
			ID: 10, Event: ledger.EventSubmitted, By: 1,
			Commit: "abc", Base: "base", Reason: "why",
			Causes: []ledger.Cause{{Kind: "event", ID: 1}},
			At:     since,
		})
		got := f.quality(t, 1, since)
		qualityWant(t, "present items", got, Quality{Required: 3})
	})

	t.Run("base only required with a commit", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{{
			Event:   ledger.EventSubmitted,
			Require: []string{"base"},
			Tell:    []rules.Role{rules.RoleOwner},
		}}})
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since})
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(20, ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, Commit: "abc", At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "base with commit", got, Quality{Required: 1, Missing: 1})
	})

	t.Run("returned note counts as reason", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{{
			Event:   ledger.EventReturned,
			Require: []string{"reason"},
			Tell:    []rules.Role{rules.RoleOwner},
		}}})
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventReturned})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Note: "duplicate", At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "returned note", got, Quality{Required: 1})
	})

	t.Run("dispatched plan metrics exempt after earlier report and replanned always required", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{
			{Event: ledger.EventDispatched, Require: []string{"plan-declared-items"}, Tell: []rules.Role{rules.RoleOwner}},
			{Event: ledger.EventReplanned, Require: []string{"plan-declared-items"}, Tell: []rules.Role{rules.RoleOwner}},
		}})
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventReplanned})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventCreated, By: 1, At: since},
			ledger.EventRecord{ID: 11, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 2}, At: since},
			ledger.EventRecord{ID: 12, Event: ledger.EventDispatched, By: 1, At: since},
			ledger.EventRecord{ID: 13, Event: ledger.EventReplanned, By: 1, At: since},
		)
		f.putItem(ledger.Item{ID: 20, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 21, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		got := f.quality(t, 1, since)
		qualityWant(t, "plan metrics", got, Quality{Required: 3, Missing: 1})
	})

	t.Run("service landings and deleted events are not counted", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{{
			Event:   ledger.EventLanded,
			Require: []string{"base"},
			Tell:    []rules.Role{rules.RoleOwner},
		}}})
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventLanded})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventLanded, By: 0, Commit: "abc", At: since})
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventLanded})
		f.putEvents(20, ledger.EventRecord{ID: 20, Event: ledger.EventLanded, By: 1, Commit: "abc", At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "service landing", got, Quality{Required: 1, Missing: 1})
	})

	t.Run("deleted event excluded", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{{
			Event:   ledger.EventSubmitted,
			Require: []string{"reason"},
			Tell:    []rules.Role{rules.RoleOwner},
		}}})
		f.setBaseline(t, 0)
		f.ql.deleted[10] = true
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since})
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(20, ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "deleted event", got, Quality{Required: 1, Missing: 1})
	})

	t.Run("since and baseline boundaries", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{{
			Event:   ledger.EventSubmitted,
			Require: []string{"reason"},
			Tell:    []rules.Role{rules.RoleOwner},
		}}})
		f.setBaseline(t, 20)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, At: since})
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(20, ledger.EventRecord{ID: 21, Event: ledger.EventSubmitted, By: 1, At: since})
		f.putItem(ledger.Item{ID: 30, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(30, ledger.EventRecord{ID: 22, Event: ledger.EventSubmitted, By: 1, At: since.Add(-time.Second)})
		got := f.quality(t, 1, since)
		qualityWant(t, "missing boundaries", got, Quality{Required: 1, Missing: 1})
	})
}

// TestContentQualityReturnCount checks return-count findings and their window
// and baseline boundaries.
func TestContentQualityReturnCount(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	emptyContent := func() *rules.Rules { return &rules.Rules{Content: []rules.Content{}} }

	t.Run("no later submission does not count", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventReturned})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "no later submission", got, Quality{})
	})

	t.Run("missing handled items", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
			ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, At: since},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "missing handled", got, Quality{Required: 1, Missing: 1})
	})

	t.Run("mismatched and matching handled items", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
			ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 2}, At: since},
		)
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(20,
			ledger.EventRecord{ID: 20, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
			ledger.EventRecord{ID: 21, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 3}, At: since},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "handled counts", got, Quality{Required: 2, Mismatched: 1})
	})

	t.Run("only last submission before next return counts", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
			ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 0}, At: since},
			ledger.EventRecord{ID: 12, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 2}, At: since},
			ledger.EventRecord{ID: 13, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "last submission", got, Quality{Required: 1, Mismatched: 1})
	})

	t.Run("each return with a later submission counts", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 2}, At: since},
			ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 2}, At: since},
			ledger.EventRecord{ID: 12, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 1}, At: since},
			ledger.EventRecord{ID: 13, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 0}, At: since},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "two returns", got, Quality{Required: 2, Mismatched: 1})
	})

	t.Run("return without returned items is ignored", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, At: since},
			ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted, By: 1, At: since},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "no returned items", got, Quality{})
	})

	t.Run("window applies to the submission", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since.Add(-time.Hour)},
			ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 2}, At: since},
		)
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(20,
			ledger.EventRecord{ID: 20, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
			ledger.EventRecord{ID: 21, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 2}, At: since.Add(-time.Second)},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "return window", got, Quality{Required: 1, Mismatched: 1})
	})

	t.Run("baseline applies to the last submission", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 20)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
			ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, At: since},
			ledger.EventRecord{ID: 21, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 2}, At: since},
		)
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(20,
			ledger.EventRecord{ID: 5, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
			ledger.EventRecord{ID: 15, Event: ledger.EventSubmitted, By: 1, Metrics: map[string]float64{"handled-items": 2}, At: since},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "return baseline", got, Quality{Required: 1, Mismatched: 1})
	})
}

// TestContentQualityWorkItemCount checks work-item count findings, withdrawn
// and reopened work items, and the latest report boundary.
func TestContentQualityWorkItemCount(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	emptyContent := func() *rules.Rules { return &rules.Rules{Content: []rules.Content{}} }

	t.Run("withdrawn excluded and reopened included", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventDispatched})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 2}, At: since})
		f.putItem(ledger.Item{ID: 11, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
		f.putItem(ledger.Item{ID: 12, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventReopened})
		f.putItem(ledger.Item{ID: 13, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		got := f.quality(t, 1, since)
		qualityWant(t, "work items match", got, Quality{Required: 1})
	})

	t.Run("mismatch counts", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventDispatched})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 3}, At: since})
		f.putItem(ledger.Item{ID: 11, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 12, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventCompleted})
		f.putItem(ledger.Item{ID: 13, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
		got := f.quality(t, 1, since)
		qualityWant(t, "work items mismatch", got, Quality{Required: 1, Mismatched: 1})
	})

	for _, status := range []ledger.Event{ledger.EventWithdrawn, ledger.EventLanded, ledger.EventCompleted} {
		status := status
		t.Run("ended unit "+string(status)+" excluded and not queried", func(t *testing.T) {
			t.Parallel()
			f := newQualityFixture(t, now)
			f.setRules(emptyContent())
			f.setBaseline(t, 0)
			f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: status, Ended: true})
			f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 3}, At: since})
			f.putItem(ledger.Item{ID: 11, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
			got := f.quality(t, 1, since)
			qualityWant(t, "ended unit", got, Quality{})
			if n := f.callCount("WorkItemCounts"); n != 0 {
				t.Errorf("WorkItemCounts calls = %d, want 0", n)
			}
		})
	}

	t.Run("active unit still queried and mismatched", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventDispatched})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 3}, At: since})
		f.putItem(ledger.Item{ID: 11, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 12, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventWithdrawn, Ended: true})
		f.putEvents(20, ledger.EventRecord{ID: 20, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 9}, At: since})
		f.putItem(ledger.Item{ID: 21, Parent: 20, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		got := f.quality(t, 1, since)
		qualityWant(t, "active unit", got, Quality{Required: 1, Mismatched: 1})
		calls := f.methods("WorkItemCounts")
		if len(calls) != 1 || len(calls[0].Items) != 1 || calls[0].Items[0] != 10 {
			t.Errorf("WorkItemCounts calls = %+v, want one for parent 10", calls)
		}
	})

	t.Run("never reported is not counted", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventStarted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventStarted, By: 1, At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "never reported", got, Quality{})
	})

	t.Run("latest report and its window are used", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventReplanned})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 1}, At: since},
			ledger.EventRecord{ID: 11, Event: ledger.EventReplanned, By: 1, Metrics: map[string]float64{"plan-declared-items": 2}, At: since},
		)
		f.putItem(ledger.Item{ID: 11, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 12, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventReplanned})
		f.putEvents(20,
			ledger.EventRecord{ID: 20, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 1}, At: since},
			ledger.EventRecord{ID: 21, Event: ledger.EventReplanned, By: 1, Metrics: map[string]float64{"plan-declared-items": 2}, At: since.Add(-time.Second)},
		)
		f.putItem(ledger.Item{ID: 21, Parent: 20, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 22, Parent: 20, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		got := f.quality(t, 1, since)
		qualityWant(t, "latest report", got, Quality{Required: 1})
	})

	t.Run("baseline applies to the latest report event", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 21)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventReplanned})
		f.putEvents(10,
			ledger.EventRecord{ID: 20, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 9}, At: since},
			ledger.EventRecord{ID: 21, Event: ledger.EventReplanned, By: 1, Metrics: map[string]float64{"plan-declared-items": 2}, At: since},
		)
		f.putItem(ledger.Item{ID: 11, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 12, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventReplanned})
		f.putEvents(20,
			ledger.EventRecord{ID: 30, Event: ledger.EventDispatched, By: 1, Metrics: map[string]float64{"plan-declared-items": 9}, At: since},
			ledger.EventRecord{ID: 31, Event: ledger.EventReplanned, By: 1, Metrics: map[string]float64{"plan-declared-items": 2}, At: since},
		)
		f.putItem(ledger.Item{ID: 21, Parent: 20, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 22, Parent: 20, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		got := f.quality(t, 1, since)
		qualityWant(t, "work item baseline", got, Quality{Required: 1})
	})
}

// TestContentQualityBaseChecks checks early and late base findings, size
// states, ratio and line thresholds, and window and baseline boundaries.
func TestContentQualityBaseChecks(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	emptyContent := func() *rules.Rules { return &rules.Rules{Content: []rules.Content{}} }

	t.Run("early base size states and window", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		addUnit := func(item ledger.ItemID, event ledger.EventID, at time.Time, size ledger.Size, withSize bool) {
			f.putItem(ledger.Item{ID: item, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
			f.putEvents(item, ledger.EventRecord{ID: event, Event: ledger.EventSubmitted, By: 1, At: at})
			if withSize {
				f.putSize(event, size)
			}
		}
		addUnit(10, 10, since, qualityReadySize(10, 5, 0), true)
		addUnit(20, 20, since, qualityReadySize(10, 5, 99), true)
		addUnit(30, 30, since, ledger.Size{State: ledger.SizePending}, true)
		addUnit(40, 40, since, ledger.Size{State: ledger.SizeNoCommits}, true)
		addUnit(50, 50, since, ledger.Size{State: ledger.SizeUnavailable}, true)
		addUnit(60, 60, since, ledger.Size{}, false)
		addUnit(70, 70, since.Add(-time.Second), qualityReadySize(10, 5, 0), true)
		got := f.quality(t, 1, since)
		qualityWant(t, "early base", got, Quality{Required: 2, Mismatched: 1})
	})

	t.Run("early base baseline boundary", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 20)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, At: since})
		f.putSize(20, qualityReadySize(10, 5, 0))
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(20, ledger.EventRecord{ID: 21, Event: ledger.EventSubmitted, By: 1, At: since})
		f.putSize(21, qualityReadySize(10, 5, 99))
		f.putItem(ledger.Item{ID: 30, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(30, ledger.EventRecord{ID: 22, Event: ledger.EventSubmitted, By: 1, At: since.Add(-time.Second)})
		f.putSize(22, qualityReadySize(10, 5, 0))
		got := f.quality(t, 1, since)
		qualityWant(t, "early base baseline", got, Quality{Required: 1, Mismatched: 1})
	})

	t.Run("late base ratios and size states", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		addLanded := func(item ledger.ItemID, subSize, landSize ledger.Size, withSub, withLand bool) {
			f.putItem(ledger.Item{ID: item, Kind: ledger.KindUnit, Status: ledger.EventLanded})
			subID := ledger.EventID(item*10 + 1)
			landID := ledger.EventID(item*10 + 2)
			f.putEvents(item,
				ledger.EventRecord{ID: subID, Event: ledger.EventSubmitted, By: 1, Commit: "1111111", At: since},
				ledger.EventRecord{ID: landID, Event: ledger.EventLanded, By: 0, At: since},
			)
			if withSub {
				f.putSize(subID, subSize)
			}
			if withLand {
				f.putSize(landID, landSize)
			}
		}
		addLanded(10, qualityReadySize(50, 50, 0), qualityReadySize(100, 100, 0), true, true)   // 100 vs 200: 2x, diff 100.
		addLanded(20, qualityReadySize(50, 50, 0), qualityReadySize(100, 101, 0), true, true)   // 100 vs 201: mismatch.
		addLanded(30, qualityReadySize(300, 200, 0), qualityReadySize(500, 499, 0), true, true) // 500 vs 999: below 2x.
		addLanded(40, qualityReadySize(30, 30, 0), qualityReadySize(400, 300, 0), true, true)   // 60 vs 700: mismatch.
		addLanded(50, qualityReadySize(60, 40, 0), ledger.Size{State: ledger.SizePending}, true, true)
		addLanded(60, ledger.Size{State: ledger.SizePending}, qualityReadySize(300, 200, 0), true, true)
		addLanded(70, qualityReadySize(60, 40, 0), ledger.Size{State: ledger.SizeNoCommits}, true, true)
		addLanded(80, qualityReadySize(60, 40, 0), ledger.Size{State: ledger.SizeUnavailable}, true, true)
		f.putItem(ledger.Item{ID: 90, Kind: ledger.KindUnit, Status: ledger.EventLanded})
		f.putEvents(90, ledger.EventRecord{ID: 902, Event: ledger.EventLanded, By: 0, At: since})
		f.putSize(902, qualityReadySize(300, 200, 0))
		f.putItem(ledger.Item{ID: 100, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(100, ledger.EventRecord{ID: 1001, Event: ledger.EventSubmitted, By: 1, At: since})
		f.putSize(1001, qualityReadySize(60, 40, 0))
		addLanded(110, qualityReadySize(60, 40, 0), ledger.Size{}, true, false)
		got := f.quality(t, 1, since)
		qualityWant(t, "late base", got, Quality{Required: 13, Mismatched: 2})
	})

	t.Run("late base compares an older landing with a newer submission", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 20)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventLanded})
		f.putEvents(10,
			ledger.EventRecord{ID: 21, Event: ledger.EventSubmitted, By: 1, Commit: "1111111", At: since},
			ledger.EventRecord{ID: 15, Event: ledger.EventLanded, By: 0, At: since.Add(-24 * time.Hour)},
		)
		f.putSize(21, qualityReadySize(30, 30, 0))
		f.putSize(15, qualityReadySize(400, 300, 0))
		got := f.quality(t, 1, since)
		qualityWant(t, "old landing", got, Quality{Required: 2, Mismatched: 1})
	})

	t.Run("late base window and baseline use the submission", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 20)
		add := func(item ledger.ItemID, subID, landID ledger.EventID, subAt time.Time) {
			f.putItem(ledger.Item{ID: item, Kind: ledger.KindUnit, Status: ledger.EventLanded})
			f.putEvents(item,
				ledger.EventRecord{ID: subID, Event: ledger.EventSubmitted, By: 1, Commit: "1111111", At: subAt},
				ledger.EventRecord{ID: landID, Event: ledger.EventLanded, By: 0, At: since},
			)
			f.putSize(subID, qualityReadySize(30, 30, 0))
			f.putSize(landID, qualityReadySize(400, 300, 0))
		}
		add(10, 20, 21, since)
		add(20, 22, 23, since)
		add(30, 24, 25, since.Add(-time.Second))
		got := f.quality(t, 1, since)
		qualityWant(t, "late base window", got, Quality{Required: 2, Mismatched: 1})
	})

	resubmitted := func(f *qualityFixture, item ledger.ItemID, first ledger.EventID, firstAt time.Time) {
		f.putItem(ledger.Item{ID: item, Kind: ledger.KindUnit, Status: ledger.EventLanded})
		f.putEvents(item,
			ledger.EventRecord{ID: first, Event: ledger.EventSubmitted, By: 1, Commit: "1111111", At: firstAt},
			ledger.EventRecord{ID: first + 1, Event: ledger.EventReturned, By: 1, Note: "rework", At: firstAt},
			ledger.EventRecord{ID: first + 2, Event: ledger.EventSubmitted, By: 1, Commit: "2222222", At: since},
			ledger.EventRecord{ID: first + 3, Event: ledger.EventLanded, By: 0, At: since},
		)
		f.putSize(first, qualityReadySize(900, 70, 0))
		f.putSize(first+2, qualityReadySize(0, 0, 0))
		f.putSize(first+3, qualityReadySize(902, 70, 0))
	}

	t.Run("late base reads a submission of the round before the window", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		resubmitted(f, 10, 11, since.Add(-time.Hour))
		got := f.quality(t, 1, since)
		qualityWant(t, "round before window", got, Quality{Required: 2})
	})

	t.Run("late base reads a submission of the round before the baseline", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 21)
		resubmitted(f, 10, 21, since)
		got := f.quality(t, 1, since)
		qualityWant(t, "round before baseline", got, Quality{Required: 2})
	})
}

// TestContentQualityOccurredTime checks occurrence-time findings across
// adjacent events, commit times, backfilled events and window boundaries.
func TestContentQualityOccurredTime(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	t0 := since.Add(-2 * time.Hour)
	emptyContent := func() *rules.Rules { return &rules.Rules{Content: []rules.Content{}} }

	t.Run("adjacency, equality, backfill and commit comparisons", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)

		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventStarted, By: 1, At: t0},
			ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, At: since, OccurredAt: t0.Add(-time.Minute)},
		)
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventApproved})
		f.putEvents(20,
			ledger.EventRecord{ID: 30, Event: ledger.EventSubmitted, By: 1, At: since, OccurredAt: t0.Add(5 * time.Minute)},
			ledger.EventRecord{ID: 40, Event: ledger.EventApproved, By: 1, At: t0},
		)
		f.putItem(ledger.Item{ID: 30, Kind: ledger.KindUnit, Status: ledger.EventApproved})
		f.putEvents(30,
			ledger.EventRecord{ID: 50, Event: ledger.EventStarted, By: 1, At: t0},
			ledger.EventRecord{ID: 51, Event: ledger.EventSubmitted, By: 1, At: since, OccurredAt: t0},
			ledger.EventRecord{ID: 52, Event: ledger.EventApproved, By: 1, At: t0},
		)
		f.putItem(ledger.Item{ID: 40, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(40,
			ledger.EventRecord{ID: 60, Event: ledger.EventStarted, By: 1, At: t0},
			ledger.EventRecord{ID: 61, Event: ledger.EventStarted, By: 1, Backfilled: true, At: t0.Add(30 * time.Minute)},
			ledger.EventRecord{ID: 62, Event: ledger.EventSubmitted, By: 1, At: since, OccurredAt: t0.Add(10 * time.Minute)},
			ledger.EventRecord{ID: 63, Event: ledger.EventApproved, By: 1, Backfilled: true, At: t0.Add(5 * time.Minute)},
		)
		f.putItem(ledger.Item{ID: 50, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(50, ledger.EventRecord{
			ID: 70, Event: ledger.EventSubmitted, By: 1, At: since,
			OccurredAt: t0.Add(-time.Second), CommitAt: t0,
		})
		f.putItem(ledger.Item{ID: 60, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(60, ledger.EventRecord{
			ID: 80, Event: ledger.EventSubmitted, By: 1, At: since,
			OccurredAt: t0, CommitAt: t0,
		})
		f.putItem(ledger.Item{ID: 70, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(70, ledger.EventRecord{
			ID: 90, Event: ledger.EventSubmitted, By: 1, At: since, OccurredAt: t0,
		})

		got := f.quality(t, 1, since)
		qualityWant(t, "occurred time", got, Quality{Required: 6, Mismatched: 3})
	})

	t.Run("window uses the recorded event", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventStarted, By: 1, At: t0},
			ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, At: since, OccurredAt: t0.Add(-time.Hour)},
		)
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(20,
			ledger.EventRecord{ID: 30, Event: ledger.EventStarted, By: 1, At: t0},
			ledger.EventRecord{ID: 40, Event: ledger.EventSubmitted, By: 1, At: since.Add(-time.Second), OccurredAt: t0.Add(-time.Hour)},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "occurred window", got, Quality{Required: 1, Mismatched: 1})
	})

	t.Run("baseline uses the recorded event", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(emptyContent())
		f.setBaseline(t, 20)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventStarted, By: 1, At: t0},
			ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, At: since, OccurredAt: t0.Add(-time.Hour)},
		)
		f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(20,
			ledger.EventRecord{ID: 30, Event: ledger.EventStarted, By: 1, At: t0},
			ledger.EventRecord{ID: 21, Event: ledger.EventSubmitted, By: 1, At: since, OccurredAt: t0.Add(-time.Hour)},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "occurred baseline", got, Quality{Required: 1, Mismatched: 1})
	})
}

// TestContentQualityCombinedFindings checks that several findings recorded on
// one event each count toward the denominators.
func TestContentQualityCombinedFindings(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	f := newQualityFixture(t, now)
	f.setRules(&rules.Rules{Content: []rules.Content{{
		Event:   ledger.EventSubmitted,
		Require: []string{"reason"},
		Tell:    []rules.Role{rules.RoleOwner},
	}}})
	f.setBaseline(t, 0)
	f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	f.putEvents(10,
		ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since.Add(-time.Hour)},
		ledger.EventRecord{ID: 20, Event: ledger.EventSubmitted, By: 1, Commit: "abc", Metrics: map[string]float64{"handled-items": 2}, At: since},
	)
	f.putSize(20, qualityReadySize(10, 5, 99))
	got := f.quality(t, 1, since)
	qualityWant(t, "combined findings", got, Quality{Required: 3, Missing: 1, Mismatched: 2})
}

// TestContentQualityCorrections checks that corrections are counted by their
// correction time rather than by event registration time.
func TestContentQualityCorrections(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	f := newQualityFixture(t, now)
	f.setRules(&rules.Rules{Content: []rules.Content{{
		Event:   ledger.EventSubmitted,
		Require: []string{"reason"},
		Tell:    []rules.Role{rules.RoleOwner},
	}}})
	f.setBaseline(t, 0)
	f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since.Add(-10 * 24 * time.Hour)})
	f.ql.corrections = []qualityCorrection{
		{project: 1, at: since.Add(-time.Nanosecond)},
		{project: 1, at: since},
		{project: 1, at: since.Add(time.Hour)},
	}
	got := f.quality(t, 1, since)
	qualityWant(t, "corrections", got, Quality{Corrected: 2})
}

// TestContentQualityProjectSeparation checks that counts and corrections are
// computed only for the requested project.
func TestContentQualityProjectSeparation(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	f := newQualityFixture(t, now)
	f.setRules(&rules.Rules{Content: []rules.Content{{
		Event:   ledger.EventSubmitted,
		Require: []string{"reason"},
		Tell:    []rules.Role{rules.RoleOwner},
	}}})
	f.setBaseline(t, 0)

	f.putItem(ledger.Item{Project: 1, ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	f.putEvents(10,
		ledger.EventRecord{ID: 10, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
		ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted, By: 1, Commit: "abc", Metrics: map[string]float64{"handled-items": 2}, At: since},
	)
	f.putSize(11, qualityReadySize(10, 5, 0))

	f.putItem(ledger.Item{Project: 2, ID: 20, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	f.putEvents(20,
		ledger.EventRecord{ID: 20, Event: ledger.EventReturned, By: 1, Metrics: map[string]float64{"returned-items": 3}, At: since},
		ledger.EventRecord{ID: 21, Event: ledger.EventSubmitted, By: 1, Reason: "done", Commit: "abc", Metrics: map[string]float64{"handled-items": 2}, At: since},
	)
	f.putSize(21, qualityReadySize(10, 5, 0))

	f.ql.corrections = []qualityCorrection{
		{project: 1, at: since.Add(-time.Second)},
		{project: 1, at: since},
		{project: 1, at: since.Add(time.Hour)},
		{project: 2, at: since},
	}

	qualityWant(t, "project 1", f.quality(t, 1, since), Quality{Required: 3, Missing: 1, Mismatched: 1, Corrected: 2})
	qualityWant(t, "project 2", f.quality(t, 2, since), Quality{Required: 3, Mismatched: 1, Corrected: 1})
}

// TestContentQualityDismissedAnomaliesStillCounted checks that dismissing a
// content anomaly does not change the quality figures.
func TestContentQualityDismissedAnomaliesStillCounted(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	f := newQualityFixture(t, now)
	f.setRules(&rules.Rules{Content: []rules.Content{{
		Event:   ledger.EventSubmitted,
		Require: []string{"reason"},
		Tell:    []rules.Role{rules.RoleOwner},
	}}})
	f.setBaseline(t, 0)
	f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since})

	dismissedAt := now
	basis := `{"basis":"missing:reason","tips":[]}`
	row := currentInsertRow(t, f.db, anomalyRow{
		ProjectID:      1,
		Kind:           KindContentIncorrect,
		Key:            "event/10",
		ItemID:         itemIDPointer(10),
		Since:          since,
		Text:           "unit 10: submission 10 is missing reason",
		Basis:          basis,
		RaisedAt:       &dismissedAt,
		DismissedAt:    &dismissedAt,
		DismissedBasis: &basis,
	})
	if current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil); err != nil || len(current) != 0 {
		t.Fatalf("Current after dismissing anomaly %d = (%+v, %v), want none", row.ID, current, err)
	}
	got := f.quality(t, 1, since)
	qualityWant(t, "dismissed anomaly", got, Quality{Required: 1, Missing: 1})
}

// TestContentQualityReadErrors checks that ledger read failures are returned.
func TestContentQualityReadErrors(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	newReady := func(t *testing.T) *qualityFixture {
		t.Helper()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{}})
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since})
		return f
	}

	t.Run("snapshot failure", func(t *testing.T) {
		t.Parallel()
		f := newReady(t)
		sentinel := errors.New("snapshot failed")
		f.led.failOn("ContentSnapshot", sentinel)
		got, err := f.svc.ContentQuality(f.db, 1, since)
		if !errors.Is(err, sentinel) {
			t.Fatalf("ContentQuality error = %v, want %v", err, sentinel)
		}
		qualityWant(t, "snapshot failure", got, Quality{})
	})

	t.Run("work item counts failure", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{}})
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventDispatched})
		f.putEvents(10, ledger.EventRecord{
			ID: 10, Event: ledger.EventDispatched, By: 1,
			Metrics: map[string]float64{"plan-declared-items": 1}, At: since,
		})
		sentinel := errors.New("work items failed")
		f.led.failOn("WorkItemCounts", sentinel)
		got, err := f.svc.ContentQuality(f.db, 1, since)
		if !errors.Is(err, sentinel) {
			t.Fatalf("ContentQuality error = %v, want %v", err, sentinel)
		}
		qualityWant(t, "work item counts failure", got, Quality{})
	})

	t.Run("baseline failure", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{}})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := f.svc.ContentQuality(f.db.WithContext(ctx), 1, since)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ContentQuality error = %v, want context canceled", err)
		}
		qualityWant(t, "baseline failure", got, Quality{})
	})
}

// TestContentQualityQueryErrors checks that corrections and change size
// failures fail ContentQuality instead of returning zeroed or partial figures.
func TestContentQualityQueryErrors(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	newReady := func(t *testing.T) *qualityFixture {
		t.Helper()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{}})
		f.setBaseline(t, 0)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since})
		f.led.putSize(10, qualityReadySize(5, 0, 0))
		return f
	}

	t.Run("corrections failure", func(t *testing.T) {
		t.Parallel()
		f := newReady(t)
		sentinel := errors.New("corrections failed")
		f.led.failOn("Corrections", sentinel)
		got, err := f.svc.ContentQuality(f.db, 1, since)
		if !errors.Is(err, sentinel) {
			t.Fatalf("ContentQuality error = %v, want %v", err, sentinel)
		}
		qualityWant(t, "corrections failure", got, Quality{})
	})

	t.Run("size query failure", func(t *testing.T) {
		t.Parallel()
		f := newReady(t)
		sentinel := errors.New("sizes failed")
		f.led.failOn("SizeOfMany", sentinel)
		got, err := f.svc.ContentQuality(f.db, 1, since)
		if !errors.Is(err, sentinel) {
			t.Fatalf("ContentQuality error = %v, want %v", err, sentinel)
		}
		qualityWant(t, "size query failure", got, Quality{})
	})
}

// TestContentQualityReadsInCallerTransaction checks that all reads use the
// caller's transaction and that lower calls are not repeated per row.
func TestContentQualityReadsInCallerTransaction(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	f := newQualityFixture(t, now)
	f.setRules(&rules.Rules{Content: []rules.Content{}})
	f.setBaseline(t, 1)
	f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventLanded})
	f.putEvents(10,
		ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, Commit: "1111111", At: since},
		ledger.EventRecord{ID: 11, Event: ledger.EventLanded, By: 0, At: since},
	)
	f.putSize(10, qualityReadySize(10, 5, 0))
	f.putSize(11, qualityReadySize(10, 5, 0))
	f.ql.corrections = []qualityCorrection{{project: 1, at: since}}

	var got Quality
	var txSeen *gorm.DB
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		txSeen = tx
		var err error
		got, err = f.svc.ContentQuality(tx, 1, since)
		return err
	}); err != nil {
		t.Fatalf("ContentQuality in read transaction: %v", err)
	}
	qualityWant(t, "transaction", got, Quality{Required: 2, Corrected: 1})

	snapshots := f.methods("ContentSnapshot")
	if len(snapshots) != 1 || snapshots[0].Tx != txSeen || snapshots[0].Project != 1 || snapshots[0].AfterEvent != 1 {
		t.Errorf("ContentSnapshot calls = %+v, want one on caller transaction for project 1 after 1", snapshots)
	}
	for _, method := range []string{"List", "EventsSince", "SizeOf"} {
		if calls := f.methods(method); len(calls) != 0 {
			t.Errorf("%s calls = %+v, want none", method, calls)
		}
	}
	sizes := f.methods("SizeOfMany")
	if len(sizes) != 1 || sizes[0].Tx != txSeen {
		t.Fatalf("SizeOfMany calls = %+v, want one on caller transaction", sizes)
	}
	seenEvents := map[ledger.EventID]bool{}
	for _, event := range sizes[0].EventIDs {
		seenEvents[event] = true
	}
	if len(sizes[0].EventIDs) != 2 || !seenEvents[10] || !seenEvents[11] {
		t.Errorf("SizeOfMany event IDs = %v, want 10 and 11", sizes[0].EventIDs)
	}
	if len(f.ql.correctionCalls) != 1 {
		t.Fatalf("Corrections calls = %d, want 1", len(f.ql.correctionCalls))
	}
	corr := f.ql.correctionCalls[0]
	if corr.tx != txSeen || corr.project != 1 || !corr.since.Equal(since) {
		t.Errorf("Corrections call = %+v, want project 1 since %v on caller transaction", corr, since)
	}
}
