package reconcile

import (
	"sort"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
)

// referenceContentQuality reproduces the original full-scan ContentQuality
// algorithm from the fixture's fake ledger data.
func referenceContentQuality(t *testing.T, f *qualityFixture, project external.ProjectID, since time.Time) Quality {
	t.Helper()
	out := Quality{}
	for _, correction := range f.ql.corrections {
		if correction.project != project {
			continue
		}
		if !since.IsZero() && correction.at.Before(since) {
			continue
		}
		out.Corrected++
	}
	r := f.svc.activeRulesSnapshot()
	if r == nil || r.Content == nil {
		return out
	}
	baseline, ok, err := readContentBaseline(f.db)
	if err != nil {
		t.Fatalf("reference baseline: %v", err)
	}
	if !ok {
		return out
	}
	items := make([]ledger.Item, 0, len(f.led.items))
	for _, item := range f.led.items {
		if item.Project == project {
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	byItem := make(map[ledger.ItemID][]ledger.EventRecord)
	for _, item := range items {
		for _, event := range f.led.events[item.ID] {
			if f.ql.deleted[event.ID] {
				continue
			}
			byItem[item.ID] = append(byItem[item.ID], event)
		}
	}
	sizes := make(map[ledger.EventID]ledger.Size)
	load := func(event ledger.EventID) {
		size := f.led.sizes[event]
		if size.State != "" {
			sizes[event] = size
		}
	}
	for _, item := range items {
		if item.Kind != ledger.KindUnit {
			continue
		}
		evs := byItem[item.ID]
		for _, event := range evs {
			if event.Event == ledger.EventSubmitted && event.ID > baseline && !event.At.Before(since) {
				load(event.ID)
			}
		}
		if item.Status != ledger.EventLanded {
			continue
		}
		lastLand := -1
		for i := len(evs) - 1; i >= 0; i-- {
			if evs[i].Event == ledger.EventLanded {
				lastLand = i
				break
			}
		}
		var round []ledger.EventRecord
		for i := lastLand - 1; i >= 0 && evs[i].Event != ledger.EventReopened; i-- {
			if evs[i].Event == ledger.EventSubmitted {
				round = append(round, evs[i])
			}
		}
		if len(round) == 0 || round[0].ID <= baseline || round[0].At.Before(since) {
			continue
		}
		for _, event := range round {
			load(event.ID)
		}
		load(evs[lastLand].ID)
	}
	findings := judgeContentFindings(contentCheckInput{
		Items:    items,
		Events:   byItem,
		Sizes:    sizes,
		Content:  r.Content,
		Baseline: baseline,
	})
	for _, f := range findings {
		if f.EventAt.Before(since) {
			continue
		}
		out.Required++
		switch f.Status {
		case contentMissing:
			out.Missing++
		case contentMismatched:
			out.Mismatched++
		}
	}
	return out
}

func qualitySetBaseline(t *testing.T, f *qualityFixture, baseline ledger.EventID) {
	t.Helper()
	res := f.db.Model(&positionRow{}).
		Where("name = ? AND project_id = ?", positionNameContent, 0).
		Update("seq", int64(baseline))
	if res.Error != nil {
		t.Fatalf("set content baseline %d: %v", baseline, res.Error)
	}
	if res.RowsAffected == 0 {
		f.setBaseline(t, baseline)
	}
}

func TestContentQualityNoCandidateFastPath(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	contentRule := &rules.Rules{Content: []rules.Content{{
		Event:   ledger.EventSubmitted,
		Require: []string{"reason"},
		Tell:    []rules.Role{rules.RoleOwner},
	}}}

	t.Run("baseline equals largest event", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(contentRule)
		f.setBaseline(t, 11)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventStarted, By: 1, At: since},
			ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted, By: 1, At: since},
		)
		f.ql.corrections = []qualityCorrection{{project: 1, at: since}}

		got := f.quality(t, 1, since)
		qualityWant(t, "baseline equals largest event", got, Quality{Corrected: 1})
		snapshots := f.methods("ContentSnapshot")
		if len(snapshots) != 1 || snapshots[0].Project != 1 || snapshots[0].AfterEvent != 11 {
			t.Errorf("ContentSnapshot calls = %+v, want one for project 1 after 11", snapshots)
		}
		for _, method := range []string{"List", "EventsSince", "SizeOf", "SizeOfMany", "WorkItemCounts"} {
			if n := f.callCount(method); n != 0 {
				t.Errorf("%s calls on fast path = %d, want 0", method, n)
			}
		}
	})

	t.Run("baseline above largest event", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(contentRule)
		f.setBaseline(t, 50)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted, By: 1, At: since})
		got := f.quality(t, 1, since)
		qualityWant(t, "baseline above largest event", got, Quality{})
		for _, method := range []string{"List", "EventsSince", "SizeOf", "SizeOfMany", "WorkItemCounts"} {
			if n := f.callCount(method); n != 0 {
				t.Errorf("%s calls with baseline above events = %d, want 0", method, n)
			}
		}
	})

	t.Run("later event deleted", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(contentRule)
		f.setBaseline(t, 10)
		f.ql.deleted[11] = true
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10,
			ledger.EventRecord{ID: 10, Event: ledger.EventStarted, By: 1, At: since},
			ledger.EventRecord{ID: 11, Event: ledger.EventSubmitted, By: 1, At: since},
		)
		got := f.quality(t, 1, since)
		qualityWant(t, "later event deleted", got, Quality{})
		if n := f.callCount("ContentSnapshot"); n != 1 {
			t.Errorf("ContentSnapshot calls = %d, want 1", n)
		}
		for _, method := range []string{"List", "EventsSince", "SizeOf", "SizeOfMany", "WorkItemCounts"} {
			if n := f.callCount(method); n != 0 {
				t.Errorf("%s calls with only deleted candidates = %d, want 0", method, n)
			}
		}
	})
}

func TestContentQualityCandidateCalls(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)

	t.Run("submission loads items and batch sizes", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{}})
		f.setBaseline(t, 5)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
		f.putEvents(10, ledger.EventRecord{ID: 10, Event: ledger.EventSubmitted, By: 1, At: since})
		f.putSize(10, qualityReadySize(10, 5, 0))

		got := f.quality(t, 1, since)
		qualityWant(t, "candidate submission", got, Quality{Required: 1})
		for _, method := range []string{"List", "EventsSince", "SizeOf"} {
			if n := f.callCount(method); n != 0 {
				t.Errorf("%s calls = %d, want 0", method, n)
			}
		}
		if n := f.callCount("ContentSnapshot"); n != 1 {
			t.Errorf("ContentSnapshot calls = %d, want 1", n)
		}
		sizes := f.methods("SizeOfMany")
		if len(sizes) != 1 || len(sizes[0].EventIDs) != 1 || sizes[0].EventIDs[0] != 10 {
			t.Errorf("SizeOfMany calls = %+v, want one for event 10", sizes)
		}
		if n := f.callCount("WorkItemCounts"); n != 0 {
			t.Errorf("WorkItemCounts calls = %d, want 0", n)
		}
	})

	t.Run("work item report loads counts", func(t *testing.T) {
		t.Parallel()
		f := newQualityFixture(t, now)
		f.setRules(&rules.Rules{Content: []rules.Content{}})
		f.setBaseline(t, 5)
		f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventDispatched})
		f.putEvents(10, ledger.EventRecord{
			ID: 10, Event: ledger.EventDispatched, By: 1,
			Metrics: map[string]float64{"plan-declared-items": 2}, At: since,
		})
		f.putItem(ledger.Item{ID: 11, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
		f.putItem(ledger.Item{ID: 12, Parent: 10, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})

		got := f.quality(t, 1, since)
		qualityWant(t, "work item report", got, Quality{Required: 1, Mismatched: 1})
		counts := f.methods("WorkItemCounts")
		if len(counts) != 1 || len(counts[0].Items) != 1 || counts[0].Items[0] != 10 {
			t.Errorf("WorkItemCounts calls = %+v, want one for parent 10", counts)
		}
		if n := f.callCount("SizeOfMany"); n != 0 {
			t.Errorf("SizeOfMany calls = %d, want 0", n)
		}
	})
}

func TestContentQualityMatchesReference(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(24 * time.Hour)
	t0 := since.Add(-48 * time.Hour)
	rec := func(id ledger.EventID, event ledger.Event, by session.SessionID, at time.Time) ledger.EventRecord {
		return ledger.EventRecord{ID: id, Event: event, By: by, At: at, Metrics: map[string]float64{}}
	}
	fullContent := func() *rules.Rules {
		return &rules.Rules{Content: []rules.Content{
			{Event: ledger.EventSubmitted, Require: []string{"reason", "causes", "base"}, Tell: []rules.Role{rules.RoleOwner}},
			{Event: ledger.EventDispatched, Require: []string{"plan-declared-items", "plan-code-lines"}, Tell: []rules.Role{rules.RoleOwner}},
			{Event: ledger.EventReplanned, Require: []string{"plan-declared-items"}, Tell: []rules.Role{rules.RoleOwner}},
			{Event: ledger.EventReturned, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}},
			{Event: ledger.EventLanded, Require: []string{"base"}, Tell: []rules.Role{rules.RoleOwner}},
			{Event: ledger.EventStarted, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner}},
		}}
	}

	f := newQualityFixture(t, now)

	f.putItem(ledger.Item{ID: 10, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	f.putEvents(10,
		rec(10, ledger.EventCreated, 1, t0),
		func() ledger.EventRecord {
			e := rec(11, ledger.EventDispatched, 1, t0.Add(time.Minute))
			e.Metrics = map[string]float64{"plan-declared-items": 2, "plan-code-lines": 10, "plan-files": 1}
			return e
		}(),
		rec(12, ledger.EventDispatched, 1, t0.Add(2*time.Minute)),
		rec(13, ledger.EventReplanned, 1, t0.Add(3*time.Minute)),
		func() ledger.EventRecord {
			e := rec(14, ledger.EventSubmitted, 1, since.Add(-time.Second))
			e.Commit, e.Reason, e.Base = "aaa", "done", "b0"
			e.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
			return e
		}(),
		rec(15, ledger.EventSubmitted, 1, since),
	)

	f.putItem(ledger.Item{ID: 11, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	rec20 := rec(20, ledger.EventReturned, 1, since)
	rec20.Metrics = map[string]float64{"returned-items": 3}
	rec21 := rec(21, ledger.EventSubmitted, 1, since)
	rec21.Commit, rec21.Reason, rec21.Base = "ccc", "r", "b"
	rec21.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
	rec21.Metrics = map[string]float64{"handled-items": 2}
	rec22 := rec(22, ledger.EventReturned, 1, since.Add(time.Hour))
	rec22.Metrics = map[string]float64{"returned-items": 2}
	rec23 := rec(23, ledger.EventSubmitted, 1, since.Add(2*time.Hour))
	rec23.Commit, rec23.Reason, rec23.Base = "cdc", "r", "b"
	rec23.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
	rec23.Metrics = map[string]float64{"handled-items": 2}
	f.putEvents(11, rec20, rec21, rec22, rec23)

	f.putItem(ledger.Item{ID: 12, Kind: ledger.KindUnit, Status: ledger.EventLanded})
	rec31 := rec(31, ledger.EventSubmitted, 1, since)
	rec31.Commit, rec31.Reason, rec31.Base = "ddd", "r", "b"
	rec31.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
	rec32 := rec(32, ledger.EventLanded, 0, since.Add(time.Hour))
	rec32.Commit = "eee"
	f.putEvents(12, rec(30, ledger.EventStarted, 1, t0), rec31, rec32)
	f.putSize(31, qualityReadySize(30, 30, 99))
	f.putSize(32, qualityReadySize(200, 200, 0))

	f.putItem(ledger.Item{ID: 13, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	rec40 := rec(40, ledger.EventSubmitted, 1, since)
	rec40.Commit, rec40.Reason, rec40.Base = "fff", "r", "b"
	rec40.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
	f.putEvents(13, rec40)
	f.putSize(40, ledger.Size{State: ledger.SizePending})

	f.putItem(ledger.Item{ID: 14, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	rec51 := rec(51, ledger.EventSubmitted, 1, since)
	rec51.Commit, rec51.Reason, rec51.Base = "ggg", "r", "b"
	rec51.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
	rec51.OccurredAt = t0.Add(-5 * time.Minute)
	rec52 := rec(52, ledger.EventApproved, 1, t0)
	rec52.Backfilled = true
	rec53 := rec(53, ledger.EventSubmitted, 1, since.Add(time.Hour))
	rec53.Commit, rec53.Reason, rec53.Base = "hhh", "r", "b"
	rec53.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
	rec53.OccurredAt = t0.Add(20 * time.Minute)
	rec53.CommitAt = t0.Add(30 * time.Minute)
	rec54 := rec(54, ledger.EventApproved, 1, since.Add(2*time.Hour))
	rec54.OccurredAt = t0
	rec54.Commit = "iii"
	rec54.CommitAt = t0.Add(30 * time.Minute)
	f.putEvents(14, rec(50, ledger.EventStarted, 1, t0), rec51, rec52, rec53, rec54)

	f.putItem(ledger.Item{ID: 15, Kind: ledger.KindUnit, Status: ledger.EventDispatched})
	rec60 := rec(60, ledger.EventDispatched, 1, since)
	rec60.Metrics = map[string]float64{"plan-declared-items": 3}
	f.putEvents(15, rec60)
	f.putItem(ledger.Item{ID: 16, Parent: 15, Kind: ledger.KindWorkItem, Status: ledger.EventStarted})
	f.putEvents(16, rec(61, ledger.EventStarted, 1, since))
	f.putItem(ledger.Item{ID: 17, Parent: 15, Kind: ledger.KindWorkItem, Status: ledger.EventWithdrawn})
	f.putEvents(17, rec(62, ledger.EventWithdrawn, 1, since))
	f.putItem(ledger.Item{ID: 18, Parent: 15, Kind: ledger.KindWorkItem, Status: ledger.EventReopened})
	f.putEvents(18, rec(63, ledger.EventReopened, 1, since))

	f.putItem(ledger.Item{ID: 19, Kind: ledger.KindUnit, Status: ledger.EventDispatched})
	rec80 := rec(80, ledger.EventDispatched, 1, since)
	rec80.Metrics = map[string]float64{"plan-declared-items": 1}
	f.putEvents(19,
		rec80,
		rec(81, ledger.EventCreated, 1, since.Add(time.Minute)),
		rec(82, ledger.EventDispatched, 1, since.Add(2*time.Minute)),
	)

	f.putItem(ledger.Item{ID: 20, Kind: ledger.KindUnit, Status: ledger.EventLanded})
	rec100 := rec(100, ledger.EventSubmitted, 1, since)
	rec100.Commit, rec100.Reason, rec100.Base = "jjj", "r", "b"
	rec100.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
	rec95 := rec(95, ledger.EventLanded, 0, since.Add(-24*time.Hour))
	rec95.Commit = "kkk"
	f.putEvents(20, rec100, rec95)
	f.putSize(100, qualityReadySize(30, 30, 0))
	f.putSize(95, qualityReadySize(400, 300, 0))

	f.putItem(ledger.Item{ID: 21, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	rec110 := rec(110, ledger.EventSubmitted, 1, since)
	rec110.Commit, rec110.Reason, rec110.Base = "lll", "r", "b"
	rec110.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
	rec111 := rec(111, ledger.EventReturned, 1, since.Add(time.Hour))
	rec111.Metrics = map[string]float64{"returned-items": 1}
	f.putEvents(21, rec(5, ledger.EventCreated, 1, t0), rec110, rec111)

	f.putItem(ledger.Item{ID: 22, Kind: ledger.KindUnit, Status: ledger.EventSubmitted})
	f.ql.deleted[120] = true
	f.putEvents(22,
		rec(6, ledger.EventCreated, 1, t0),
		rec(120, ledger.EventSubmitted, 1, since),
	)

	f.putItem(ledger.Item{ID: 23, Kind: ledger.KindTask, Status: ledger.EventCreated})
	f.putEvents(23, rec(130, ledger.EventCreated, 1, since), rec(131, ledger.EventCompleted, 0, since.Add(time.Hour)))

	f.putItem(ledger.Item{ID: 24, Kind: ledger.KindUnit, Status: ledger.EventLanded})
	submission := func(id ledger.EventID, at time.Time) ledger.EventRecord {
		e := rec(id, ledger.EventSubmitted, 1, at)
		e.Commit, e.Reason, e.Base = "mmm", "r", "b"
		e.Causes = []ledger.Cause{{Kind: "event", ID: 1}}
		return e
	}
	rec142 := rec(142, ledger.EventReopened, 1, t0.Add(2*time.Minute))
	rec142.Note = "again"
	f.putEvents(24,
		submission(140, t0),
		rec(141, ledger.EventLanded, 0, t0.Add(time.Minute)),
		rec142,
		submission(143, since.Add(-time.Second)),
		rec(144, ledger.EventReturned, 1, since),
		submission(145, since.Add(time.Hour)),
		rec(146, ledger.EventLanded, 0, since.Add(2*time.Hour)),
	)
	f.putSize(140, qualityReadySize(540, 100, 0))
	f.putSize(141, qualityReadySize(540, 100, 0))
	f.putSize(143, qualityReadySize(900, 70, 0))
	f.putSize(145, qualityReadySize(0, 0, 0))
	f.putSize(146, qualityReadySize(902, 70, 0))

	f.putSize(14, qualityReadySize(10, 5, 0))
	f.putSize(15, ledger.Size{State: ledger.SizeUnavailable})
	f.ql.corrections = []qualityCorrection{
		{project: 1, at: since.Add(-time.Second)},
		{project: 1, at: since},
		{project: 1, at: since.Add(time.Hour)},
		{project: 2, at: since},
	}

	ruleSets := []struct {
		name  string
		rules *rules.Rules
	}{
		{"full", fullContent()},
		{"empty", &rules.Rules{Content: []rules.Content{}}},
		{"nil content", &rules.Rules{}},
		{"changed", &rules.Rules{Content: []rules.Content{
			{Event: ledger.EventSubmitted, Kind: ledger.KindUnit, Require: []string{"reason", "plan-files"}, Tell: []rules.Role{rules.RoleOwner}},
			{Event: ledger.EventLanded, Require: []string{"causes"}, Tell: []rules.Role{rules.RoleOwner}},
			{Event: ledger.EventReturned, Require: []string{"note"}, Tell: []rules.Role{rules.RoleOwner}},
		}}},
		{"duplicate rules", &rules.Rules{Content: []rules.Content{
			{Event: ledger.EventSubmitted, Require: []string{"reason", "reason"}, Tell: []rules.Role{rules.RoleOwner}},
			{Event: ledger.EventSubmitted, Require: []string{"base"}, Tell: []rules.Role{rules.RoleAssignee}},
		}}},
	}
	baselines := []ledger.EventID{0, 12, 21, 60, 100, 110, 131, 143, 200}
	sinces := []time.Time{
		t0.Add(-time.Hour),
		since,
		since.Add(time.Hour),
		since.Add(3 * time.Hour),
		since.Add(24 * time.Hour),
	}

	checkAll := func(label string) {
		t.Helper()
		for _, rs := range ruleSets {
			f.setRules(rs.rules)
			for _, baseline := range baselines {
				qualitySetBaseline(t, f, baseline)
				for _, windowStart := range sinces {
					got := f.quality(t, 1, windowStart)
					want := referenceContentQuality(t, f, 1, windowStart)
					if got != want {
						t.Fatalf("%s rules=%s baseline=%d since=%s: quality = %+v, want %+v",
							label, rs.name, baseline, windowStart, got, want)
					}
				}
			}
		}
	}

	checkAll("initial")
	f.putSize(40, qualityReadySize(10, 5, 77))
	checkAll("size became ready")
	f.putSize(31, ledger.Size{State: ledger.SizeUnavailable})
	checkAll("early base size unavailable")
	f.putSize(32, ledger.Size{State: ledger.SizePending})
	checkAll("landing size pending")
	f.putSize(14, qualityReadySize(50, 50, 0))
	checkAll("old submission size added")
	f.ql.deleted[110] = true
	checkAll("candidate event deleted")
	f.putSize(143, ledger.Size{State: ledger.SizePending})
	checkAll("earlier submission of the round pending")
}
