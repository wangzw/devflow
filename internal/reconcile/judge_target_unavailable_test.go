package reconcile

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func timingTargetApprovedFixture(now time.Time, title string) (*judgeFixture, ledger.ItemID, time.Time) {
	f := newJudgeFixture(now)
	unit := f.item(ledger.KindUnit, 0, 7, title)
	f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
	return f, unit, f.in.Now
}

func timingTargetRule(after string, expect []string, limit time.Duration) rules.Within {
	return timingTestFixed(after, ledger.KindUnit, expect, limit, rules.RoleOwner)
}

func timingTargetTextContains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("Text = %q, want substring %q", text, part)
		}
	}
}

// TestJudgeTimingTargetUnavailableBoundaries checks clipping and the exact
// limit boundary for target unavailable intervals on Approved and Unboarded
// rules.
func TestJudgeTimingTargetUnavailableBoundaries(t *testing.T) {
	t.Parallel()
	base := timingTestNow()

	t.Run("elapsed equal limit not raised and one nanosecond over raised", func(t *testing.T) {
		t.Parallel()
		f, _, start := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(2 * time.Minute), End: base.Add(7 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(15 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want from %v", c.Basis, start)
		}
		timingTargetTextContains(t, c.Text, "10 minutes passed since Approved", "limit 10 minutes", timingTargetUnavailableSuffix)
	})

	t.Run("start equals timing start", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base, End: base.Add(4 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(14 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
	})

	t.Run("end equals timing start", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(-4 * time.Minute), End: base}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(10 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no target suffix for interval ending at start", c.Text)
		}
		timingTargetTextContains(t, c.Text, "10 minutes passed")
	})

	t.Run("start equals now", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(14 * time.Minute), End: base.Add(20 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(14 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no target suffix when interval starts at now", c.Text)
		}
		timingTargetTextContains(t, c.Text, "14 minutes passed")
	})

	t.Run("end equals now", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(5 * time.Minute), End: base.Add(12 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(12 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 5m: got %+v, want none", got)
		}
		f.advance(5*time.Minute + time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
	})

	t.Run("closed interval spanning now clips to now", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(5 * time.Minute), End: base.Add(30 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(12 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("at 12m crossing now: got %+v, want none", got)
		}
		f.advance(23 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("at 35m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
	})

	t.Run("open interval through now", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(5 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("open interval at 3h: got %+v, want none", got)
		}
		f.in.TargetUnavailable[0].End = base.Add(20 * time.Minute)
		f.advance(base.Add(25 * time.Minute).Sub(f.in.Now))
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("closed interval at 25m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
	})

	t.Run("zero length and empty intervals ignored", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{
			{Start: base.Add(3 * time.Minute), End: base.Add(3 * time.Minute)},
			{},
			{Start: time.Time{}, End: base.Add(4 * time.Minute)},
		}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(10 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no suffix for ignored intervals", c.Text)
		}
		timingTargetTextContains(t, c.Text, "10 minutes passed")
	})

	t.Run("future start and negative interval ignored", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{
			{Start: base.Add(20 * time.Minute), End: base.Add(25 * time.Minute)},
			{Start: base.Add(5 * time.Minute), End: base.Add(3 * time.Minute)},
		}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(10 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no suffix for ignored intervals", c.Text)
		}
		timingTargetTextContains(t, c.Text, "10 minutes passed")
	})

	t.Run("interval starts before timing start", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(-5 * time.Minute), End: base.Add(3 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(13 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
	})

	t.Run("open interval starts before timing start", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(-5 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("open interval from before start at 3h: got %+v, want none", got)
		}
	})
}

// TestJudgeTimingTargetUnavailableNoRecoveryExtension checks target intervals
// deduct only their recorded length while gaps keep the recovery extension.
func TestJudgeTimingTargetUnavailableNoRecoveryExtension(t *testing.T) {
	t.Parallel()
	base := timingTestNow()

	t.Run("target interval not extended by interval", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.Interval = 7 * time.Minute
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(2 * time.Minute), End: base.Add(5 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(13 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 10m after recorded 3m target interval: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
	})

	t.Run("gap with same recorded span still extended", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.Interval = 7 * time.Minute
		f.in.Gaps = []ledger.Span{{From: base.Add(2 * time.Minute), To: base.Add(5 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(13 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("gap extended to 10m at 13m: got %+v, want none", got)
		}
		f.advance(7 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("gap extended elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no target suffix for gap only", c.Text)
		}
		timingTargetTextContains(t, c.Text, "10 minutes passed")
	})
}

// TestJudgeTimingTargetUnavailableOverlap checks adjacent, overlapping and
// cross-type spans are merged once before deducting.
func TestJudgeTimingTargetUnavailableOverlap(t *testing.T) {
	t.Parallel()
	base := timingTestNow()

	t.Run("adjacent intervals count once", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{
			{Start: base, End: base.Add(3 * time.Minute)},
			{Start: base.Add(3 * time.Minute), End: base.Add(6 * time.Minute)},
		}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(16 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
	})

	t.Run("multiple overlapping conditions count once", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{
			{Start: base.Add(1 * time.Minute), End: base.Add(5 * time.Minute)},
			{Start: base.Add(3 * time.Minute), End: base.Add(7 * time.Minute)},
			{Start: base.Add(6 * time.Minute), End: base.Add(9 * time.Minute)},
		}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(18 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
	})

	type otherAdd func(f *judgeFixture, unit ledger.ItemID)
	cases := []struct {
		name  string
		apply otherAdd
	}{
		{
			name: "pending",
			apply: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Pendings[unit] = []ledger.Span{{From: base.Add(5 * time.Minute), To: base.Add(15 * time.Minute)}}
			},
		},
		{
			name: "blocked",
			apply: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
					ledger.StepBoard: {{From: base.Add(5 * time.Minute), To: base.Add(15 * time.Minute)}},
				}
			},
		},
		{
			name: "outage",
			apply: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Outages = []external.Outage{{Source: external.SourceRemote, From: base.Add(5 * time.Minute), To: base.Add(15 * time.Minute)}}
			},
		},
		{
			name: "gap",
			apply: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Gaps = []ledger.Span{{From: base.Add(5 * time.Minute), To: base.Add(15 * time.Minute)}}
			},
		},
		{
			name: "all",
			apply: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Pendings[unit] = []ledger.Span{{From: base.Add(2 * time.Minute), To: base.Add(6 * time.Minute)}}
				f.in.Blocked[unit] = map[ledger.Step][]ledger.Span{
					ledger.StepBoard: {{From: base.Add(4 * time.Minute), To: base.Add(8 * time.Minute)}},
				}
				f.in.Outages = []external.Outage{{Source: external.SourceRemote, From: base.Add(6 * time.Minute), To: base.Add(12 * time.Minute)}}
				f.in.Gaps = []ledger.Span{{From: base.Add(10 * time.Minute), To: base.Add(15 * time.Minute)}}
			},
		},
	}
	for _, tc := range cases {
		t.Run("overlap with "+tc.name+" counts once", func(t *testing.T) {
			t.Parallel()
			f, unit, _ := timingTargetApprovedFixture(base, "Unit")
			f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(1 * time.Minute), End: base.Add(10 * time.Minute)}}
			tc.apply(f, unit)
			rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventLanded), 10*time.Minute)
			f.advance(24 * time.Minute)
			if got := timingTestRun(f, rule); len(got.Found) != 0 {
				t.Fatalf("elapsed 10m with merged 14m untimed: got %+v, want none", got)
			}
			f.advance(time.Nanosecond)
			c := timingTestSingle(t, timingTestRun(f, rule))
			timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
			if count := strings.Count(c.Text, timingTargetUnavailableSuffix); count != 1 {
				t.Errorf("Text = %q, suffix count = %d, want 1", c.Text, count)
			}
		})
	}
}

// TestJudgeTimingTargetUnavailableExpectCoverage checks every expect value on
// Approved and Unboarded rules deducts target intervals.
func TestJudgeTimingTargetUnavailableExpectCoverage(t *testing.T) {
	t.Parallel()
	base := timingTestNow()

	cases := []struct {
		name   string
		after  ledger.Event
		expect []ledger.Event
	}{
		{name: "approved boarded", after: ledger.EventApproved, expect: []ledger.Event{ledger.EventBoarded}},
		{name: "approved completed", after: ledger.EventApproved, expect: []ledger.Event{ledger.EventCompleted}},
		{name: "approved started", after: ledger.EventApproved, expect: []ledger.Event{ledger.EventStarted}},
		{name: "approved composite list", after: ledger.EventApproved, expect: []ledger.Event{ledger.EventBoarded, ledger.EventStarted, ledger.EventCompleted}},
		{name: "unboarded boarded", after: ledger.EventUnboarded, expect: []ledger.Event{ledger.EventBoarded}},
		{name: "unboarded started", after: ledger.EventUnboarded, expect: []ledger.Event{ledger.EventStarted}},
		{name: "unboarded completed", after: ledger.EventUnboarded, expect: []ledger.Event{ledger.EventCompleted}},
		{name: "unboarded composite list", after: ledger.EventUnboarded, expect: []ledger.Event{ledger.EventBoarded, ledger.EventStarted, ledger.EventCompleted}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(base)
			unit := f.item(ledger.KindUnit, 0, 7, "Unit")
			f.record(unit, ledger.EventRecord{Event: tc.after})
			f.in.TargetUnavailable = []unavailableSpan{{Start: base, End: base.Add(5 * time.Minute)}}
			wantExpect := make([]string, len(tc.expect))
			for i, e := range tc.expect {
				wantExpect[i] = string(e)
			}
			rule := timingTargetRule(string(tc.after), wantExpect, 10*time.Minute)
			f.advance(15 * time.Minute)
			if got := timingTestRun(f, rule); len(got.Found) != 0 {
				t.Fatalf("elapsed 10m: got %+v, want none", got)
			}
			f.advance(time.Nanosecond)
			c := timingTestSingle(t, timingTestRun(f, rule))
			timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
		})
	}

	t.Run("empty rule kind applies to unit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(base)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
		f.in.TargetUnavailable = []unavailableSpan{{Start: base, End: base.Add(5 * time.Minute)}}
		rule := timingTestFixed(string(ledger.EventUnboarded), "", timingTestNames(ledger.EventStarted), 10*time.Minute, rules.RoleOwner)
		f.advance(15 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("elapsed 10m: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		timingTargetTextContains(t, c.Text, "10 minutes passed since Unboarded", timingTargetUnavailableSuffix)
	})
}

// TestJudgeTimingTargetUnavailableUnboardedRework checks Unboarded rework time
// is still deducted for target unavailable periods, fixing the accepted side
// effect, and clips pre-unboard intervals.
func TestJudgeTimingTargetUnavailableUnboardedRework(t *testing.T) {
	t.Parallel()
	base := timingTestNow()
	f := newJudgeFixture(base)
	unit := f.item(ledger.KindUnit, 0, 7, "Unit")
	f.record(unit, ledger.EventRecord{Event: ledger.EventApproved})
	f.record(unit, ledger.EventRecord{Event: ledger.EventBoarded})
	f.record(unit, ledger.EventRecord{Event: ledger.EventUnboarded})
	unboardedAt := f.in.Now
	f.in.TargetUnavailable = []unavailableSpan{
		{Start: base.Add(-1 * time.Minute), End: base.Add(2 * time.Minute)},
		{Start: unboardedAt.Add(6 * time.Minute), End: unboardedAt.Add(8 * time.Minute)},
	}
	rule := timingTargetRule(string(ledger.EventUnboarded), timingTestNames(ledger.EventStarted), 10*time.Minute)
	f.advance(14 * time.Minute)
	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("elapsed 10m after 4m clipped target time: got %+v, want none", got)
	}
	f.advance(time.Nanosecond)
	c := timingTestSingle(t, timingTestRun(f, rule))
	if c.Key != "unboarded/unit/started/owner/item/1" {
		t.Errorf("Key = %q", c.Key)
	}
	if c.Basis != "from:"+unboardedAt.UTC().Format(time.RFC3339Nano) {
		t.Errorf("Basis = %q, want unboarded %v", c.Basis, unboardedAt)
	}
	timingTargetTextContains(t, c.Text, "10 minutes passed since Unboarded", timingTargetUnavailableSuffix)
}

// TestJudgeTimingTargetUnavailableNonApplicableRules checks other after rules
// and target-ci project rules do not deduct target intervals.
func TestJudgeTimingTargetUnavailableNonApplicableRules(t *testing.T) {
	t.Parallel()
	base := timingTestNow()

	cases := []struct {
		name   string
		after  ledger.Event
		status ledger.Event
		expect ledger.Event
	}{
		{name: "created", after: ledger.EventCreated, status: ledger.EventCreated, expect: ledger.EventDispatched},
		{name: "dispatched", after: ledger.EventDispatched, status: ledger.EventDispatched, expect: ledger.EventStarted},
		{name: "started", after: ledger.EventStarted, status: ledger.EventStarted, expect: ledger.EventSubmitted},
		{name: "submitted", after: ledger.EventSubmitted, status: ledger.EventSubmitted, expect: ledger.EventApproved},
		{name: "returned", after: ledger.EventReturned, status: ledger.EventReturned, expect: ledger.EventStarted},
		{name: "boarded", after: ledger.EventBoarded, status: ledger.EventBoarded, expect: ledger.EventLanded},
		{name: "landed", after: ledger.EventLanded, status: ledger.EventLanded, expect: ledger.EventCompleted},
		{name: "completed", after: ledger.EventCompleted, status: ledger.EventCompleted, expect: ledger.EventReopened},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(base)
			unit := f.item(ledger.KindUnit, 0, 7, "Unit")
			if tc.status != ledger.EventCreated {
				f.record(unit, ledger.EventRecord{Event: tc.status})
			}
			if tc.status == ledger.EventLanded || tc.status == ledger.EventCompleted {
				for i := range f.in.Items {
					if f.in.Items[i].ID == unit {
						f.in.Items[i].Ended = false
						f.in.Items[i].EndedAt = time.Time{}
					}
				}
			}
			f.in.TargetUnavailable = []unavailableSpan{{Start: base, End: base.Add(5 * time.Minute)}}
			rule := timingTargetRule(string(tc.after), timingTestNames(tc.expect), 10*time.Minute)
			f.advance(10*time.Minute + time.Nanosecond)
			c := timingTestSingle(t, timingTestRun(f, rule))
			if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
				t.Errorf("Text = %q, want no target suffix for %s", c.Text, tc.after)
			}
			timingTargetTextContains(t, c.Text, "10 minutes passed", "limit 10 minutes")
		})
	}

	t.Run("dependency waiting", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(base)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
		f.in.Blocking[unit] = &ledger.Blocking{Step: ledger.StepStart, Since: base}
		f.in.TargetUnavailable = []unavailableSpan{{Start: base, End: base.Add(5 * time.Minute)}}
		rule := timingTestFixed(rules.DependencyWaiting, ledger.KindUnit, timingTestNames(rules.DependenciesMet), 10*time.Minute, rules.RoleOwner)
		f.advance(10*time.Minute + time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no target suffix for dependency waiting", c.Text)
		}
		timingTargetTextContains(t, c.Text, "10 minutes passed")
	})

	t.Run("children ended", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(base)
		task := f.item(ledger.KindTask, 0, 1, "Task")
		u := f.item(ledger.KindUnit, task, 2, "u")
		f.record(u, ledger.EventRecord{Event: ledger.EventCompleted})
		f.in.TargetUnavailable = []unavailableSpan{{Start: base, End: base.Add(5 * time.Minute)}}
		rule := timingTestFixed(rules.ChildrenEnded, ledger.KindTask, timingTestNames(ledger.EventCompleted), 10*time.Minute, rules.RoleOwner)
		f.advance(10*time.Minute + time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no target suffix for children ended", c.Text)
		}
		timingTargetTextContains(t, c.Text, "10 minutes passed")
	})

	t.Run("target ci started", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(base)
		f.in.Facts.CI = &external.CIRound{Commit: "abcdef1234567", StartedAt: base}
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(1 * time.Minute), End: base.Add(6 * time.Minute)}}
		rule := timingTestFixed(rules.TargetCIStarted, "", timingTestNames(rules.TargetCIFinished), 10*time.Minute, rules.RoleOwner)
		f.advance(10*time.Minute + time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no target suffix for target-ci-started", c.Text)
		}
		timingTargetTextContains(t, c.Text, "10 minutes passed since the latest CI run on the target branch started")
	})

	t.Run("target ci failed", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(base)
		round := &external.CIRound{Commit: "abcdef1234567", StartedAt: base.Add(-5 * time.Minute), FinishedAt: base, Failed: []string{"test"}}
		f.in.Facts.CI = round
		f.in.Facts.CIFailure = round
		f.in.Facts.CIFailingSince = base
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(1 * time.Minute), End: base.Add(6 * time.Minute)}}
		rule := timingTestFixed(rules.TargetCIFailed, "", timingTestNames(rules.TargetCIRecovered), 10*time.Minute, rules.RoleOwner)
		f.advance(10*time.Minute + time.Nanosecond)
		c := timingTestSingle(t, timingTestRun(f, rule))
		if strings.Contains(c.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no target suffix for target-ci-failed", c.Text)
		}
		timingTargetTextContains(t, c.Text, "10 minutes passed since CI on the target branch failed")
	})
}

// TestJudgeTimingTargetUnavailableUrgentTargetRepair checks urgent and
// target-repair titles still deduct conservatively.
func TestJudgeTimingTargetUnavailableUrgentTargetRepair(t *testing.T) {
	t.Parallel()
	base := timingTestNow()
	f, _, _ := timingTargetApprovedFixture(base, "URGENT target-repair broken main")
	f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(1 * time.Minute), End: base.Add(6 * time.Minute)}}
	rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
	f.advance(15 * time.Minute)
	if got := timingTestRun(f, rule); len(got.Found) != 0 {
		t.Fatalf("elapsed 10m: got %+v, want none", got)
	}
	f.advance(time.Nanosecond)
	c := timingTestSingle(t, timingTestRun(f, rule))
	timingTargetTextContains(t, c.Text, "10 minutes passed", timingTargetUnavailableSuffix)
}

// TestJudgeTimingTargetUnavailableTextAndBasis checks the fixed suffix,
// byte-identical text without overlap, and basis stability.
func TestJudgeTimingTargetUnavailableTextAndBasis(t *testing.T) {
	t.Parallel()
	base := timingTestNow()

	t.Run("overlap appends fixed suffix once and deductible elapsed", func(t *testing.T) {
		t.Parallel()
		f, _, start := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{
			{Start: base.Add(2 * time.Minute), End: base.Add(7 * time.Minute)},
			{Start: base.Add(3 * time.Minute), End: base.Add(5 * time.Minute)},
			{Start: base.Add(4 * time.Minute), End: base.Add(6 * time.Minute)},
		}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(17 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		want := "Unit 1 (example/app#7 Unit): 12 minutes passed since Approved without reaching Boarded; limit 10 minutes; target unavailable time excluded"
		if c.Text != want {
			t.Errorf("Text = %q\nwant %q", c.Text, want)
		}
		if count := strings.Count(c.Text, timingTargetUnavailableSuffix); count != 1 {
			t.Errorf("suffix count = %d, want 1", count)
		}
		if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want start %v", c.Basis, start)
		}
	})

	t.Run("no spans keeps original text and basis", func(t *testing.T) {
		t.Parallel()
		f, _, start := timingTargetApprovedFixture(base, "Unit")
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(11 * time.Minute)
		c := timingTestSingle(t, timingTestRun(f, rule))
		want := "Unit 1 (example/app#7 Unit): 11 minutes passed since Approved without reaching Boarded; limit 10 minutes"
		if c.Text != want {
			t.Errorf("Text = %q\nwant %q", c.Text, want)
		}
		if c.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want start %v", c.Basis, start)
		}
	})

	t.Run("non-overlapping spans keep byte-identical text and basis", func(t *testing.T) {
		t.Parallel()
		build := func(spans []unavailableSpan) candidate {
			f, _, _ := timingTargetApprovedFixture(base, "Unit")
			f.in.TargetUnavailable = spans
			rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
			f.advance(11 * time.Minute)
			return timingTestSingle(t, timingTestRun(f, rule))
		}
		baseline := build(nil)
		cases := []struct {
			name  string
			spans []unavailableSpan
		}{
			{name: "before start", spans: []unavailableSpan{{Start: base.Add(-10 * time.Minute), End: base.Add(-5 * time.Minute)}}},
			{name: "future", spans: []unavailableSpan{{Start: base.Add(20 * time.Minute), End: base.Add(30 * time.Minute)}}},
			{name: "zero length", spans: []unavailableSpan{{Start: base.Add(1 * time.Minute), End: base.Add(1 * time.Minute)}}},
			{name: "empty", spans: []unavailableSpan{{}}},
		}
		for _, tc := range cases {
			got := build(tc.spans)
			if got.Text != baseline.Text {
				t.Errorf("%s: Text = %q, want baseline %q", tc.name, got.Text, baseline.Text)
			}
			if got.Basis != baseline.Basis {
				t.Errorf("%s: Basis = %q, want baseline %q", tc.name, got.Basis, baseline.Basis)
			}
		}
	})

	t.Run("non-applicable rule keeps byte-identical text and basis", func(t *testing.T) {
		t.Parallel()
		build := func(spans []unavailableSpan) candidate {
			f := newJudgeFixture(base)
			unit := f.item(ledger.KindUnit, 0, 7, "Unit")
			f.record(unit, ledger.EventRecord{Event: ledger.EventDispatched})
			f.in.TargetUnavailable = spans
			rule := timingTargetRule(string(ledger.EventDispatched), timingTestNames(ledger.EventStarted), 10*time.Minute)
			f.advance(11 * time.Minute)
			return timingTestSingle(t, timingTestRun(f, rule))
		}
		baseline := build(nil)
		got := build([]unavailableSpan{{Start: base.Add(1 * time.Minute), End: base.Add(6 * time.Minute)}})
		if got.Text != baseline.Text {
			t.Errorf("Text = %q, want baseline %q", got.Text, baseline.Text)
		}
		if got.Basis != baseline.Basis {
			t.Errorf("Basis = %q, want baseline %q", got.Basis, baseline.Basis)
		}
	})

	t.Run("adding and closing intervals keeps basis", func(t *testing.T) {
		t.Parallel()
		f, _, start := timingTargetApprovedFixture(base, "Unit")
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(1 * time.Minute), End: base.Add(6 * time.Minute)}}
		f.advance(16 * time.Minute)
		first := timingTestSingle(t, timingTestRun(f, rule))
		if first.Basis != "from:"+start.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis with one interval = %q", first.Basis)
		}
		f.in.TargetUnavailable = nil
		second := timingTestSingle(t, timingTestRun(f, rule))
		if second.Basis != first.Basis {
			t.Errorf("Basis after closing intervals = %q, want %q", second.Basis, first.Basis)
		}
		if second.Text == first.Text {
			t.Errorf("Text did not change after closing overlapping intervals: %q", second.Text)
		}
	})

	t.Run("dismissal shifts start clips earlier spans and keeps suffix rules", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		key := candidateKey{Kind: KindOverdue, Key: "approved/unit/boarded/owner/item/1"}
		dismissedAt := base.Add(5 * time.Minute)
		f.in.Dismissed[key] = dismissedAt
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(1 * time.Minute), End: base.Add(4 * time.Minute)}}
		f.advance(15 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("25m after approval / 10m after dismissal with clipped span: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		earlier := timingTestSingle(t, timingTestRun(f, rule))
		if earlier.Basis != "from:"+dismissedAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want dismissal %v", earlier.Basis, dismissedAt)
		}
		if strings.Contains(earlier.Text, timingTargetUnavailableSuffix) {
			t.Errorf("Text = %q, want no suffix for span before dismissal", earlier.Text)
		}
		f.in.TargetUnavailable = []unavailableSpan{{Start: dismissedAt.Add(2 * time.Minute), End: dismissedAt.Add(5 * time.Minute)}}
		f.advance(dismissedAt.Add(13 * time.Minute).Sub(f.in.Now))
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("10m after dismissal minus 3m span: got %+v, want none", got)
		}
		f.advance(time.Nanosecond)
		later := timingTestSingle(t, timingTestRun(f, rule))
		if later.Basis != "from:"+dismissedAt.UTC().Format(time.RFC3339Nano) {
			t.Errorf("Basis = %q, want dismissal %v", later.Basis, dismissedAt)
		}
		timingTargetTextContains(t, later.Text, "10 minutes passed", timingTargetUnavailableSuffix)
	})
}

// TestJudgeTimingTargetUnavailableClockRollback checks future events, future
// dismissals and pathological spans never produce negative elapsed or spans.
func TestJudgeTimingTargetUnavailableClockRollback(t *testing.T) {
	t.Parallel()
	base := timingTestNow()

	t.Run("future event produces no candidate", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(base)
		unit := f.item(ledger.KindUnit, 0, 7, "Unit")
		f.record(unit, ledger.EventRecord{Event: ledger.EventApproved, At: base.Add(10 * time.Minute)})
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(5 * time.Minute), End: base.Add(8 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("future event at %v: got %+v, want none", f.in.Now, got)
		}
		f.advance(11 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 {
			t.Fatalf("1m after future event: got %+v, want none", got)
		}
	})

	t.Run("future dismissal produces no candidate", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		key := candidateKey{Kind: KindOverdue, Key: "approved/unit/boarded/owner/item/1"}
		f.in.Dismissed[key] = base.Add(20 * time.Minute)
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(1 * time.Minute), End: base.Add(6 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		f.advance(11 * time.Minute)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("future dismissal at %v: got %+v, want none", f.in.Now, got)
		}
	})

	t.Run("pathological spans never negative or outside window", func(t *testing.T) {
		t.Parallel()
		f, unit, start := timingTargetApprovedFixture(base, "Unit")
		now := base.Add(5 * time.Minute)
		f.in.TargetUnavailable = []unavailableSpan{
			{Start: base.Add(5 * time.Minute), End: base.Add(3 * time.Minute)},
			{},
			{Start: time.Time{}, End: base.Add(2 * time.Minute)},
			{Start: base.Add(2 * time.Minute), End: base.Add(1 * time.Minute)},
			{Start: base.Add(-1 * time.Hour), End: base.Add(-30 * time.Minute)},
			{Start: base.Add(1 * time.Hour), End: base.Add(2 * time.Hour)},
			{Start: base.Add(2 * time.Minute)},
		}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), 10*time.Minute)
		it, ok := f.itemByID(unit)
		if !ok {
			t.Fatal("approved unit missing")
		}
		spans, _ := timingCollectUntimed(f.in, rule, &it, start, now, nil)
		for i, span := range spans {
			if span.from.Before(start) || span.to.After(now) || !span.from.Before(span.to) {
				t.Errorf("spans[%d] = %+v, want within [%v, %v] with positive length", i, span, start, now)
			}
		}
		merged := timingMergeSpans(spans)
		if merged < 0 || merged > now.Sub(start) {
			t.Errorf("merged = %v, want between 0 and %v", merged, now.Sub(start))
		}
	})

	t.Run("full coverage clamps elapsed to zero", func(t *testing.T) {
		t.Parallel()
		f, _, _ := timingTargetApprovedFixture(base, "Unit")
		f.in.TargetUnavailable = []unavailableSpan{{Start: base.Add(-5 * time.Minute)}}
		rule := timingTargetRule(string(ledger.EventApproved), timingTestNames(ledger.EventBoarded), time.Nanosecond)
		f.advance(3 * time.Hour)
		if got := timingTestRun(f, rule); len(got.Found) != 0 || len(got.Frozen) != 0 {
			t.Fatalf("full coverage: got %+v, want none with elapsed clamped to zero", got)
		}
	})
}
