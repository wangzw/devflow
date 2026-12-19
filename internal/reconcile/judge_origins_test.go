package reconcile

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

func origNow() time.Time {
	return time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
}

func origUnit(f *judgeFixture, id ledger.ItemID, issue int, title string) ledger.ItemID {
	f.in.Items = append(f.in.Items, ledger.Item{
		ID:      id,
		Project: f.in.Project.ID,
		Kind:    ledger.KindUnit,
		Issue:   issue,
		Title:   title,
	})
	if id > f.nextItem {
		f.nextItem = id
	}
	return id
}

func origOtherUnit(f *judgeFixture, id ledger.ItemID, project external.ProjectID, issue int, title string) {
	f.in.Others[id] = ledger.Item{
		ID:      id,
		Project: project,
		Kind:    ledger.KindUnit,
		Issue:   issue,
		Title:   title,
	}
}

func origIssue(f *judgeFixture, number int, typ, title string) {
	f.in.Facts.Issues = append(f.in.Facts.Issues, external.Issue{
		Number: number,
		Title:  title,
		Open:   true,
		Type:   typ,
	})
}

func origCheckCandidate(t *testing.T, c candidate, kind Kind, item ledger.ItemID, basis, text string, grace bool, graceFrom time.Time) {
	t.Helper()
	if c.Kind != kind {
		t.Errorf("Kind = %q, want %q", c.Kind, kind)
	}
	wantKey := fmt.Sprintf("item/%d", item)
	if c.Key != wantKey {
		t.Errorf("Key = %q, want %q", c.Key, wantKey)
	}
	if c.Project != 1 || c.Item != item {
		t.Errorf("project/item = %d/%d, want 1/%d", c.Project, c.Item, item)
	}
	if !reflect.DeepEqual(c.Tell, []rules.Role{rules.RoleOwner}) {
		t.Errorf("Tell = %+v, want owner", c.Tell)
	}
	if c.Basis != basis {
		t.Errorf("Basis = %q, want %q", c.Basis, basis)
	}
	if c.Text != text {
		t.Errorf("Text = %q, want %q", c.Text, text)
	}
	if !reflect.DeepEqual(c.Sources, []external.Source{external.SourceGitHub}) {
		t.Errorf("Sources = %+v, want github", c.Sources)
	}
	if c.Grace != grace {
		t.Errorf("Grace = %v, want %v", c.Grace, grace)
	}
	if !c.GraceFrom.Equal(graceFrom) {
		t.Errorf("GraceFrom = %v, want %v", c.GraceFrom, graceFrom)
	}
	if len(c.Tips) != 0 {
		t.Errorf("Tips = %+v, want none", c.Tips)
	}
}

func origKeyList(candidates []candidate) []candidateKey {
	out := make([]candidateKey, len(candidates))
	for i, c := range candidates {
		out[i] = c.candidateKey
	}
	return out
}

// TestJudgeOriginCandidateUnits checks the unit, ID, issue and Bug type filters
// and ascending item ID order of originCandidateUnits.
func TestJudgeOriginCandidateUnits(t *testing.T) {
	t.Parallel()

	items := []ledger.Item{
		{ID: 13, Kind: ledger.KindUnit, Issue: 4, Title: "bug four"},
		{ID: 7, Kind: ledger.KindUnit, Issue: 1, Title: "bug one"},
		{ID: 5, Kind: ledger.KindUnit, Issue: 1, Title: "old bug"},
		{ID: 6, Kind: ledger.KindUnit, Issue: 1, Title: "boundary bug"},
		{ID: 8, Kind: ledger.KindUnit, Issue: 2, Title: "task type"},
		{ID: 9, Kind: ledger.KindUnit, Issue: 3, Title: "missing snapshot"},
		{ID: 10, Kind: ledger.KindUnit, Issue: 0, Title: "no issue"},
		{ID: 11, Kind: ledger.KindTask, Issue: 1, Title: "task"},
		{ID: 12, Kind: ledger.KindWorkItem, Issue: 1, Title: "work item"},
		{ID: 14, Kind: ledger.KindUnit, Issue: 5, Title: "lowercase type"},
	}
	facts := external.Facts{Issues: []external.Issue{
		{Number: 1, Type: "Bug"},
		{Number: 2, Type: "Task"},
		{Number: 4, Type: "Bug"},
		{Number: 5, Type: "bug"},
	}}
	cases := []struct {
		name        string
		originsFrom ledger.ItemID
		want        []ledger.ItemID
	}{
		{name: "strictly after origin and Bug only", originsFrom: 6, want: []ledger.ItemID{7, 13}},
		{name: "equal to origin is excluded", originsFrom: 7, want: []ledger.ItemID{13}},
		{name: "zero origin includes old bugs", originsFrom: 0, want: []ledger.ItemID{5, 6, 7, 13}},
		{name: "none after origin", originsFrom: 14, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := originCandidateUnits(items, facts, tc.originsFrom)
			var ids []ledger.ItemID
			for _, it := range got {
				ids = append(ids, it.ID)
			}
			if !reflect.DeepEqual(ids, tc.want) {
				t.Fatalf("originCandidateUnits IDs = %v, want %v", ids, tc.want)
			}
		})
	}
}

// TestOriginBasis checks the exact OriginBasis text for fixed, offset and zero
// times.
func TestOriginBasis(t *testing.T) {
	t.Parallel()

	originAt := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("UTC+8", 8*60*60))
	tracedAt := time.Date(2026, 1, 2, 4, 5, 6, 987654321, time.UTC)
	origin := ledger.DefectOrigin{At: originAt}
	trace := ledger.OriginTrace{Event: 321, TracedAt: tracedAt}
	got := OriginBasis(origin, trace)
	want := "origin-at=2026-01-01T19:04:05.123456789Z;trace-event=321;traced-at=2026-01-02T04:05:06.987654321Z"
	if got != want {
		t.Errorf("OriginBasis fixed = %q, want %q", got, want)
	}

	got = OriginBasis(ledger.DefectOrigin{}, ledger.OriginTrace{})
	want = "origin-at=-;trace-event=0;traced-at=-"
	if got != want {
		t.Errorf("OriginBasis zero = %q, want %q", got, want)
	}

	got = OriginBasis(ledger.DefectOrigin{}, ledger.OriginTrace{Event: 9, TracedAt: tracedAt})
	want = "origin-at=-;trace-event=9;traced-at=2026-01-02T04:05:06.987654321Z"
	if got != want {
		t.Errorf("OriginBasis zero origin = %q, want %q", got, want)
	}

	got = OriginBasis(origin, ledger.OriginTrace{Event: 9})
	want = "origin-at=2026-01-01T19:04:05.123456789Z;trace-event=9;traced-at=-"
	if got != want {
		t.Errorf("OriginBasis zero trace = %q, want %q", got, want)
	}
}

// TestJudgeOriginsFreeze checks that unreadable github freezes the three origin
// kinds whole and that a missing rules file does not.
func TestJudgeOriginsFreeze(t *testing.T) {
	t.Parallel()
	now := origNow()
	wantFrozen := []candidateKey{
		{Kind: KindOriginConflict},
		{Kind: KindOriginUnknown},
		{Kind: KindOriginUnrecorded},
	}
	newFixture := func(t *testing.T) (*judgeFixture, ledger.ItemID) {
		t.Helper()
		f := newJudgeFixture(now)
		unit := origUnit(f, 75, 65, "Fix export rounding")
		origIssue(f, 65, "Bug", "Fix export rounding")
		f.record(unit, ledger.EventRecord{Event: ledger.EventCreated})
		return f, unit
	}

	unreadable := []struct {
		name   string
		mutate func(*judgeFixture)
	}{
		{
			name: "read missing",
			mutate: func(f *judgeFixture) {
				delete(f.in.Facts.ReadAt, external.SourceGitHub)
			},
		},
		{
			name: "read zero",
			mutate: func(f *judgeFixture) {
				f.in.Facts.ReadAt[external.SourceGitHub] = time.Time{}
			},
		},
		{
			name: "outage open",
			mutate: func(f *judgeFixture) {
				f.in.Outages = append(f.in.Outages, external.Outage{
					Source: external.SourceGitHub,
					From:   now.Add(-time.Minute),
					Detail: "github unavailable",
				})
			},
		},
		{
			name: "outage ends later",
			mutate: func(f *judgeFixture) {
				f.in.Outages = append(f.in.Outages, external.Outage{
					Source: external.SourceGitHub,
					From:   now.Add(-time.Minute),
					To:     now.Add(time.Minute),
					Detail: "github unavailable",
				})
			},
		},
		{
			name: "read before latest gap",
			mutate: func(f *judgeFixture) {
				f.in.Facts.ReadAt[external.SourceGitHub] = now.Add(-2 * time.Minute)
				f.in.Gaps = append(f.in.Gaps, ledger.Span{
					From: now.Add(-3 * time.Minute),
					To:   now.Add(-time.Minute),
				})
			},
		},
	}
	for _, tc := range unreadable {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _ := newFixture(t)
			tc.mutate(f)
			j := judgeOrigins(f.in, newJudgeIndex(f.in))
			if len(j.Found) != 0 {
				t.Errorf("Found = %+v, want none while frozen", j.Found)
			}
			if !reflect.DeepEqual(j.Frozen, wantFrozen) {
				t.Errorf("Frozen = %+v, want %+v", j.Frozen, wantFrozen)
			}
		})
	}

	t.Run("rules nil does not freeze", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture(t)
		f.in.Rules = nil
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		c := jfFindCandidate(t, j, KindOriginUnrecorded, fmt.Sprintf("item/%d", unit))
		origCheckCandidate(t, c, KindOriginUnrecorded, unit, "", "Unit 75 (example/app#65 Fix export rounding): bug-fix unit has no introduced-by record", true, time.Time{})
	})

	t.Run("recovered outage is readable", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture(t)
		f.in.Outages = append(f.in.Outages, external.Outage{
			Source: external.SourceGitHub,
			From:   now.Add(-10 * time.Minute),
			To:     now.Add(-time.Minute),
			Detail: "github unavailable",
		})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		jfFindCandidate(t, j, KindOriginUnrecorded, fmt.Sprintf("item/%d", unit))
	})

	t.Run("read after gap is readable", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture(t)
		f.in.Gaps = append(f.in.Gaps, ledger.Span{
			From: now.Add(-3 * time.Minute),
			To:   now.Add(-time.Minute),
		})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		jfFindCandidate(t, j, KindOriginUnrecorded, fmt.Sprintf("item/%d", unit))
	})

	t.Run("missing snapshot and non-Bug skip without freezing", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		origUnit(f, 70, 60, "Missing snapshot")
		origUnit(f, 71, 61, "Task type")
		origUnit(f, 72, 62, "Bug unit")
		origIssue(f, 61, "Task", "Task type")
		origIssue(f, 62, "Bug", "Bug unit")
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		if len(j.Found) != 1 || j.Found[0].Item != 72 || j.Found[0].Kind != KindOriginUnrecorded {
			t.Fatalf("Found = %+v, want only unit 72 origin-unrecorded", j.Found)
		}
	})
}

// TestJudgeOriginsWithdrawn checks that withdrawn units skip origin-unrecorded
// and origin-unknown while origin-conflict is still checked.
func TestJudgeOriginsWithdrawn(t *testing.T) {
	t.Parallel()
	now := origNow()

	t.Run("withdrawn skips unrecorded", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 30, 60, "Withdrawn bug fix")
		origIssue(f, 60, "Bug", "Withdrawn bug fix")
		f.record(unit, ledger.EventRecord{Event: ledger.EventCreated})
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		jfWantNone(t, j)
	})

	t.Run("withdrawn skips unknown", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 31, 61, "Withdrawn unknown")
		origIssue(f, 61, "Bug", "Withdrawn unknown")
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Unknown: "logs incomplete", At: now}
		f.record(unit, ledger.EventRecord{Event: ledger.EventCreated})
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted})
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		jfWantNone(t, j)
	})

	t.Run("withdrawn still checks conflict", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 32, 62, "Withdrawn conflict")
		origIssue(f, 62, "Bug", "Withdrawn conflict")
		origUnit(f, 18, 0, "Origin unit")
		origUnit(f, 12, 0, "Writer unit")
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Items: []ledger.ItemID{18}, At: now}
		f.in.Traces[unit] = []ledger.OriginTrace{{
			Event: 501, Item: unit, Current: true, State: ledger.TraceReady, TracedAt: now,
			Lines: []ledger.TraceLine{{Fix: "1d0abcd", Commit: "77e1234", Unit: 12, Lines: 6}},
		}}
		f.record(unit, ledger.EventRecord{Event: ledger.EventCreated})
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 || j.Found[0].Kind != KindOriginConflict {
			t.Fatalf("Found = %+v, want one origin-conflict", j.Found)
		}
	})

	t.Run("reopened is checked again", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 33, 63, "Reopened bug fix")
		origIssue(f, 63, "Bug", "Reopened bug fix")
		f.record(unit, ledger.EventRecord{Event: ledger.EventCreated})
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		jfFindCandidate(t, j, KindOriginUnrecorded, fmt.Sprintf("item/%d", unit))
	})
}

// TestJudgeOriginsUnrecorded checks when origin-unrecorded is raised and its
// candidate fields and text.
func TestJudgeOriginsUnrecorded(t *testing.T) {
	t.Parallel()
	now := origNow()

	t.Run("design example and fields", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 72, 62, "Fix import encoding")
		origIssue(f, 62, "Bug", "Fix import encoding")
		f.record(unit, ledger.EventRecord{Event: ledger.EventCreated})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		c := jfFindCandidate(t, j, KindOriginUnrecorded, "item/72")
		origCheckCandidate(t, c, KindOriginUnrecorded, 72, "",
			"Unit 72 (example/app#62 Fix import encoding): bug-fix unit has no introduced-by record",
			true, time.Time{})
	})

	cases := []struct {
		name   string
		mutate func(*judgeFixture, ledger.ItemID)
	}{
		{
			name: "has origin units",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Items: []ledger.ItemID{18}, At: now}
			},
		},
		{
			name: "has unknown origin",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Unknown: "logs incomplete", At: now}
			},
		},
		{
			name: "non-Bug issue",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Facts.Issues[0].Type = "Task"
			},
		},
		{
			name: "snapshot missing issue",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Facts.Issues = nil
			},
		},
		{
			name: "no issue",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				for i := range f.in.Items {
					if f.in.Items[i].ID == unit {
						f.in.Items[i].Issue = 0
					}
				}
			},
		},
		{
			name: "origin from boundary",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.OriginsFrom = unit
			},
		},
		{
			name: "task kind with Bug issue",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				for i := range f.in.Items {
					if f.in.Items[i].ID == unit {
						f.in.Items[i].Kind = ledger.KindTask
					}
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newJudgeFixture(now)
			unit := origUnit(f, 72, 62, "Fix import encoding")
			origIssue(f, 62, "Bug", "Fix import encoding")
			f.record(unit, ledger.EventRecord{Event: ledger.EventCreated})
			tc.mutate(f, unit)
			j := judgeOrigins(f.in, newJudgeIndex(f.in))
			if len(j.Frozen) != 0 {
				t.Fatalf("Frozen = %+v, want none", j.Frozen)
			}
			if len(j.Found) != 0 {
				t.Fatalf("Found = %+v, want none", j.Found)
			}
		})
	}

	t.Run("origin boundary just below unit", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 72, 62, "Fix import encoding")
		origIssue(f, 62, "Bug", "Fix import encoding")
		f.in.OriginsFrom = unit - 1
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		jfFindCandidate(t, j, KindOriginUnrecorded, fmt.Sprintf("item/%d", unit))
	})
}

// TestJudgeOriginsUnknown checks the submitted anchor, reason basis, grace
// start and text of origin-unknown.
func TestJudgeOriginsUnknown(t *testing.T) {
	t.Parallel()
	now := origNow()
	newFixture := func(reason string) (*judgeFixture, ledger.ItemID) {
		f := newJudgeFixture(now)
		unit := origUnit(f, 71, 61, "Fix date parsing")
		origIssue(f, 61, "Bug", "Fix date parsing")
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Unknown: reason, At: now}
		f.record(unit, ledger.EventRecord{Event: ledger.EventCreated, At: now})
		return f, unit
	}

	t.Run("design example with occurred time", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture("logs incomplete")
		submittedAt := now.Add(30 * time.Minute)
		occurredAt := now.Add(20 * time.Minute)
		f.record(unit, ledger.EventRecord{
			Event:      ledger.EventSubmitted,
			At:         submittedAt,
			OccurredAt: occurredAt,
			Backfilled: true,
		})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		c := jfFindCandidate(t, j, KindOriginUnknown, "item/71")
		origCheckCandidate(t, c, KindOriginUnknown, 71, "unknown:logs incomplete",
			"Unit 71 (example/app#61 Fix date parsing): submitted while introduced-by is unknown: logs incomplete",
			true, occurredAt)
	})

	t.Run("submitted without occurred time uses At", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture("logs incomplete")
		submittedAt := now.Add(25 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: submittedAt, Backfilled: true})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginUnknown, "item/71")
		origCheckCandidate(t, c, KindOriginUnknown, 71, "unknown:logs incomplete",
			"Unit 71 (example/app#61 Fix date parsing): submitted while introduced-by is unknown: logs incomplete",
			true, submittedAt)
	})

	t.Run("latest submitted sets grace start", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture("logs incomplete")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(10 * time.Minute), OccurredAt: now.Add(5 * time.Minute)})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReturned, At: now.Add(20 * time.Minute)})
		latestOccurred := now.Add(40 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(50 * time.Minute), OccurredAt: latestOccurred})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginUnknown, "item/71")
		if !c.GraceFrom.Equal(latestOccurred) {
			t.Fatalf("GraceFrom = %v, want %v", c.GraceFrom, latestOccurred)
		}
	})

	t.Run("submitted before latest reopened does not count", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture("logs incomplete")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(10 * time.Minute)})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened, At: now.Add(20 * time.Minute)})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		jfWantNone(t, j)
	})

	t.Run("submitted after latest reopened counts", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture("logs incomplete")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(10 * time.Minute)})
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened, At: now.Add(20 * time.Minute)})
		submittedAt := now.Add(35 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: submittedAt})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginUnknown, "item/71")
		if !c.GraceFrom.Equal(submittedAt) {
			t.Fatalf("GraceFrom = %v, want %v", c.GraceFrom, submittedAt)
		}
	})

	t.Run("no created or reopened sees all events", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 71, 61, "Fix date parsing")
		origIssue(f, 61, "Bug", "Fix date parsing")
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Unknown: "logs incomplete", At: now}
		submittedAt := now.Add(15 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: submittedAt})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginUnknown, "item/71")
		if !c.GraceFrom.Equal(submittedAt) {
			t.Fatalf("GraceFrom = %v, want %v", c.GraceFrom, submittedAt)
		}
	})

	t.Run("submitted before created does not count", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 71, 61, "Fix date parsing")
		origIssue(f, 61, "Bug", "Fix date parsing")
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Unknown: "logs incomplete", At: now}
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(10 * time.Minute)})
		f.record(unit, ledger.EventRecord{Event: ledger.EventCreated, At: now.Add(20 * time.Minute)})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		jfWantNone(t, j)
	})

	t.Run("withdrawn or reopened sequence", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture("logs incomplete")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(10 * time.Minute)})
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn, At: now.Add(20 * time.Minute)})
		if j := judgeOrigins(f.in, newJudgeIndex(f.in)); len(j.Found) != 0 {
			t.Fatalf("withdrawn Found = %+v, want none", j.Found)
		}
		f.record(unit, ledger.EventRecord{Event: ledger.EventReopened, At: now.Add(30 * time.Minute)})
		if j := judgeOrigins(f.in, newJudgeIndex(f.in)); len(j.Found) != 0 {
			t.Fatalf("reopened without submit Found = %+v, want none", j.Found)
		}
		submittedAt := now.Add(45 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: submittedAt})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginUnknown, "item/71")
		if !c.GraceFrom.Equal(submittedAt) {
			t.Fatalf("GraceFrom = %v, want %v", c.GraceFrom, submittedAt)
		}
	})

	t.Run("without created anchor submitted after withdrawal counts", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 71, 61, "Fix date parsing")
		origIssue(f, 61, "Bug", "Fix date parsing")
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Unknown: "logs incomplete", At: now}
		f.record(unit, ledger.EventRecord{Event: ledger.EventWithdrawn, At: now.Add(5 * time.Minute)})
		submittedAt := now.Add(15 * time.Minute)
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: submittedAt})
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginUnknown, "item/71")
		if !c.GraceFrom.Equal(submittedAt) {
			t.Fatalf("GraceFrom = %v, want %v", c.GraceFrom, submittedAt)
		}
	})

	t.Run("reason enters basis", func(t *testing.T) {
		t.Parallel()
		f1, unit1 := newFixture("logs incomplete")
		f1.record(unit1, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(10 * time.Minute)})
		c1 := jfFindCandidate(t, judgeOrigins(f1.in, newJudgeIndex(f1.in)), KindOriginUnknown, "item/71")

		f2, unit2 := newFixture("history missing")
		f2.record(unit2, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(10 * time.Minute)})
		c2 := jfFindCandidate(t, judgeOrigins(f2.in, newJudgeIndex(f2.in)), KindOriginUnknown, "item/71")

		if c1.Basis != "unknown:logs incomplete" || c2.Basis != "unknown:history missing" {
			t.Fatalf("Basis = %q and %q, want exact reason basis", c1.Basis, c2.Basis)
		}
		if c1.Basis == c2.Basis {
			t.Fatal("different reasons produced the same basis")
		}
		if c1.Text != "Unit 71 (example/app#61 Fix date parsing): submitted while introduced-by is unknown: logs incomplete" ||
			c2.Text != "Unit 71 (example/app#61 Fix date parsing): submitted while introduced-by is unknown: history missing" {
			t.Fatalf("Text = %q and %q", c1.Text, c2.Text)
		}
	})

	t.Run("unknown reason and origin items are not unknown", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture("")
		f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(10 * time.Minute)})
		if j := judgeOrigins(f.in, newJudgeIndex(f.in)); len(j.Found) != 0 {
			t.Fatalf("empty reason Found = %+v, want none", j.Found)
		}
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Items: []ledger.ItemID{18}, At: now}
		if j := judgeOrigins(f.in, newJudgeIndex(f.in)); len(j.Found) != 0 {
			t.Fatalf("origin items Found = %+v, want none", j.Found)
		}
	})
}

// TestJudgeOriginUnknownGrace checks the grace start reported for
// origin-unknown and the existing continuous-grace and recovery rules.
func TestJudgeOriginUnknownGrace(t *testing.T) {
	t.Parallel()
	now := origNow()
	f := newJudgeFixture(now)
	unit := origUnit(f, 71, 61, "Fix date parsing")
	origIssue(f, 61, "Bug", "Fix date parsing")
	f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Unknown: "logs incomplete", At: now}
	f.record(unit, ledger.EventRecord{Event: ledger.EventCreated, At: now})
	submittedAt := now.Add(10 * time.Minute)
	f.record(unit, ledger.EventRecord{Event: ledger.EventSubmitted, At: submittedAt})

	j := judgeOrigins(f.in, newJudgeIndex(f.in))
	c := jfFindCandidate(t, j, KindOriginUnknown, "item/71")
	if !c.Grace {
		t.Fatal("Grace = false, want true")
	}
	if !c.GraceFrom.Equal(submittedAt) {
		t.Fatalf("GraceFrom = %v, want %v", c.GraceFrom, submittedAt)
	}

	grace := 20 * time.Minute
	row := anomalyRow{
		ProjectID: f.in.Project.ID,
		Kind:      c.Kind,
		Key:       c.Key,
		ItemID:    itemIDPointer(c.Item),
		Since:     c.GraceFrom,
	}
	run := func(nowAt time.Time, outages []external.Outage, gapTo time.Time) listActionType {
		actions, err := compareList(listInput{
			Now:         nowAt,
			Grace:       grace,
			Project:     f.in.Project.ID,
			Rows:        []anomalyRow{row},
			Result:      judgement{Found: []candidate{c}},
			Outages:     outages,
			LatestGapTo: gapTo,
		})
		if err != nil {
			t.Fatalf("compareList: %v", err)
		}
		if len(actions) != 1 {
			t.Fatalf("actions = %+v, want one", actions)
		}
		return actions[0].Action
	}

	if got := run(submittedAt.Add(grace-time.Second), nil, time.Time{}); got != listUpdate {
		t.Errorf("before grace action = %v, want listUpdate", got)
	}
	if got := run(submittedAt.Add(grace), nil, time.Time{}); got != listRaise {
		t.Errorf("at grace action = %v, want listRaise", got)
	}

	outages := []external.Outage{{
		Source: external.SourceGitHub,
		From:   submittedAt.Add(5 * time.Minute),
		To:     submittedAt.Add(10 * time.Minute),
		Detail: "github unavailable",
	}}
	if got := run(submittedAt.Add(grace), outages, time.Time{}); got != listUpdate {
		t.Errorf("after outage recovery before new grace action = %v, want listUpdate", got)
	}
	if got := run(submittedAt.Add(grace+10*time.Minute), outages, time.Time{}); got != listRaise {
		t.Errorf("after outage recovery full grace action = %v, want listRaise", got)
	}

	gapTo := submittedAt.Add(10 * time.Minute)
	if got := run(submittedAt.Add(grace), nil, gapTo); got != listUpdate {
		t.Errorf("after service gap before new grace action = %v, want listUpdate", got)
	}
	if got := run(submittedAt.Add(grace+10*time.Minute), nil, gapTo); got != listRaise {
		t.Errorf("after service gap full grace action = %v, want listRaise", got)
	}
}

// TestJudgeOriginsConflict checks when origin-conflict is raised, current trace
// selection and candidate fields.
func TestJudgeOriginsConflict(t *testing.T) {
	t.Parallel()
	now := origNow()
	originAt := time.Date(2026, 2, 3, 4, 5, 6, 789012345, time.UTC)
	tracedAt := time.Date(2026, 2, 4, 5, 6, 7, 890123456, time.UTC)
	fix := "1d0abcd1234567890"
	commit := "77e1234567890"

	newFixture := func() (*judgeFixture, ledger.ItemID) {
		f := newJudgeFixture(now)
		unit := origUnit(f, 75, 65, "Fix export rounding")
		origIssue(f, 65, "Bug", "Fix export rounding")
		origUnit(f, 18, 47, "Old export path")
		origUnit(f, 12, 41, "Rounding helper")
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Items: []ledger.ItemID{18}, At: originAt}
		f.in.Traces[unit] = []ledger.OriginTrace{{
			Event: 501, Item: unit, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
			Lines: []ledger.TraceLine{{Fix: fix, Commit: commit, Unit: 12, Lines: 6}},
		}}
		return f, unit
	}

	t.Run("design example and fields", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture()
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		c := jfFindCandidate(t, j, KindOriginConflict, "item/75")
		wantBasis := "origin-at=2026-02-03T04:05:06.789012345Z;trace-event=501;traced-at=2026-02-04T05:06:07.890123456Z"
		wantText := "Unit 75 (example/app#65 Fix export rounding): introduced by Unit 18 (example/app#47 Old export path); code trace of fix 1d0abcd: 6 lines from 77e1234 of Unit 12 (example/app#41 Rounding helper)"
		origCheckCandidate(t, c, KindOriginConflict, unit, wantBasis, wantText, false, time.Time{})
	})

	cases := []struct {
		name   string
		mutate func(*judgeFixture, ledger.ItemID)
	}{
		{
			name: "origin has no units",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, At: originAt}
			},
		},
		{
			name: "no trace",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Traces[unit] = nil
			},
		},
		{
			name: "trace pending",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Traces[unit][0].State = ledger.TracePending
			},
		},
		{
			name: "trace unavailable",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Traces[unit][0].State = ledger.TraceUnavailable
			},
		},
		{
			name: "trace ready no lines",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Traces[unit][0].Lines = nil
			},
		},
		{
			name: "trace ready only zero units",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Traces[unit][0].Lines = []ledger.TraceLine{
					{Fix: fix, Commit: commit, Unit: 0, Lines: 6},
					{Fix: fix, Commit: "8888888888", Unit: 0, Lines: 2},
				}
			},
		},
		{
			name: "common unit",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Items: []ledger.ItemID{18, 12}, At: originAt}
				f.in.Traces[unit][0].Lines = append(f.in.Traces[unit][0].Lines, ledger.TraceLine{
					Fix: fix, Commit: "9999999999", Unit: 13, Lines: 3,
				})
			},
		},
		{
			name: "only non-current trace",
			mutate: func(f *judgeFixture, unit ledger.ItemID) {
				f.in.Traces[unit][0].Current = false
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, unit := newFixture()
			tc.mutate(f, unit)
			j := judgeOrigins(f.in, newJudgeIndex(f.in))
			if len(j.Frozen) != 0 {
				t.Fatalf("Frozen = %+v, want none", j.Frozen)
			}
			if len(j.Found) != 0 {
				t.Fatalf("Found = %+v, want none", j.Found)
			}
		})
	}

	t.Run("current trace is selected over other traces", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture()
		otherTracedAt := tracedAt.Add(time.Hour)
		// The non-current trace would conflict, the current trace shares unit 18.
		f.in.Traces[unit] = []ledger.OriginTrace{
			{
				Event: 500, Item: unit, Current: false, State: ledger.TraceReady, TracedAt: otherTracedAt,
				Lines: []ledger.TraceLine{{Fix: "aaaaaaa", Commit: "1111111", Unit: 12, Lines: 1}},
			},
			{
				Event: 502, Item: unit, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
				Lines: []ledger.TraceLine{{Fix: fix, Commit: commit, Unit: 18, Lines: 2}},
			},
		}
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("Found = %+v, want none because current trace shares unit 18", j.Found)
		}

		// Swap which trace is current: the conflicting one must be used.
		f.in.Traces[unit] = []ledger.OriginTrace{
			{
				Event: 500, Item: unit, Current: false, State: ledger.TraceReady, TracedAt: otherTracedAt,
				Lines: []ledger.TraceLine{{Fix: "aaaaaaa", Commit: "1111111", Unit: 18, Lines: 1}},
			},
			{
				Event: 502, Item: unit, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
				Lines: []ledger.TraceLine{{Fix: fix, Commit: commit, Unit: 12, Lines: 6}},
			},
		}
		j = judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginConflict, "item/75")
		wantBasis := "origin-at=2026-02-03T04:05:06.789012345Z;trace-event=502;traced-at=2026-02-04T05:06:07.890123456Z"
		if c.Basis != wantBasis {
			t.Errorf("Basis = %q, want %q", c.Basis, wantBasis)
		}
		if !strings.Contains(c.Text, "code trace of fix 1d0abcd: 6 lines from 77e1234") {
			t.Errorf("Text = %q, want current trace lines", c.Text)
		}
	})

	t.Run("current pending ignores non-current ready", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture()
		f.in.Traces[unit] = []ledger.OriginTrace{
			{
				Event: 500, Item: unit, Current: false, State: ledger.TraceReady, TracedAt: tracedAt,
				Lines: []ledger.TraceLine{{Fix: fix, Commit: commit, Unit: 12, Lines: 6}},
			},
			{
				Event: 501, Item: unit, Current: true, State: ledger.TracePending, TracedAt: tracedAt,
			},
		}
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 0 {
			t.Fatalf("Found = %+v, want none because current trace is pending", j.Found)
		}
	})

	t.Run("multiple origins cross project and fallback descriptions", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 75, 65, "Fix export")
		origIssue(f, 65, "Bug", "Fix export")
		origUnit(f, 18, 47, "Old export")
		origOtherUnit(f, 19, 2, 48, "Shared helper")
		f.in.Names[2] = "example/lib"
		origUnit(f, 12, 41, "Rounding helper")
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Items: []ledger.ItemID{19, 18, 999}, At: originAt}
		f.in.Traces[unit] = []ledger.OriginTrace{{
			Event: 501, Item: unit, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
			Lines: []ledger.TraceLine{
				{Fix: "1d0abcd", Commit: "77e1234", Unit: 12, Lines: 6},
				{Fix: "1d0abcd", Commit: "0000000", Unit: 0, Lines: 10},
				{Fix: "1d0abcd", Commit: "88f5678", Unit: 998, Lines: 2},
			},
		}}
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginConflict, "item/75")
		wantText := "Unit 75 (example/app#65 Fix export): introduced by Unit 18 (example/app#47 Old export), Unit 19 (example/lib#48 Shared helper), item 999; code trace of fix 1d0abcd: 6 lines from 77e1234 of Unit 12 (example/app#41 Rounding helper), 2 lines from 88f5678 of item 998"
		if c.Text != wantText {
			t.Errorf("Text = %q, want %q", c.Text, wantText)
		}
	})

	t.Run("no origin entry emits only unrecorded", func(t *testing.T) {
		t.Parallel()
		f, unit := newFixture()
		delete(f.in.Origins, unit)
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Found) != 1 || j.Found[0].Kind != KindOriginUnrecorded {
			t.Fatalf("Found = %+v, want only origin-unrecorded", j.Found)
		}
	})
}

// TestJudgeOriginsConflictText checks fix grouping, trace line order and
// truncation at ten writer items.
func TestJudgeOriginsConflictText(t *testing.T) {
	t.Parallel()
	now := origNow()
	tracedAt := time.Date(2026, 2, 4, 5, 6, 7, 890123456, time.UTC)

	prefix := "Unit 75 (example/app#65 Fix export): introduced by Unit 18 (Origin); "

	t.Run("groups fixes by first line order", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		unit := origUnit(f, 75, 65, "Fix export")
		origIssue(f, 65, "Bug", "Fix export")
		origUnit(f, 18, 0, "Origin")
		for i := 1; i <= 3; i++ {
			origUnit(f, ledger.ItemID(100+i), 0, fmt.Sprintf("W%d", i))
		}
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Items: []ledger.ItemID{18}, At: now}
		f.in.Traces[unit] = []ledger.OriginTrace{{
			Event: 700, Item: unit, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
			Lines: []ledger.TraceLine{
				{Fix: "f000001", Commit: "c000001", Unit: 101, Lines: 1},
				{Fix: "f000002", Commit: "c000002", Unit: 102, Lines: 2},
				{Fix: "f000001", Commit: "c000003", Unit: 103, Lines: 3},
				{Fix: "f000003", Commit: "c000000", Unit: 0, Lines: 99},
				{Fix: "f000003", Commit: "c000002", Unit: 102, Lines: 4},
			},
		}}
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginConflict, "item/75")
		want := prefix +
			"code trace of fix f000001: 1 lines from c000001 of Unit 101 (W1), 3 lines from c000003 of Unit 103 (W3); " +
			"code trace of fix f000002: 2 lines from c000002 of Unit 102 (W2); " +
			"code trace of fix f000003: 4 lines from c000002 of Unit 102 (W2)"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	var writers []string
	for i := 1; i <= 13; i++ {
		writers = append(writers, fmt.Sprintf("%d lines from c%06d of Unit %d (W%d)", i, i, 100+i, i))
	}
	lines := func(n int) []ledger.TraceLine {
		out := make([]ledger.TraceLine, 0, n)
		for i := 1; i <= n; i++ {
			fix := "f000001"
			switch {
			case i > 10:
				fix = "f000003"
			case i > 6:
				fix = "f000002"
			}
			out = append(out, ledger.TraceLine{
				Fix:    fix,
				Commit: fmt.Sprintf("c%06d", i),
				Unit:   ledger.ItemID(100 + i),
				Lines:  i,
			})
		}
		return out
	}
	setup := func(t *testing.T, n int) *judgeFixture {
		t.Helper()
		f := newJudgeFixture(now)
		unit := origUnit(f, 75, 65, "Fix export")
		origIssue(f, 65, "Bug", "Fix export")
		origUnit(f, 18, 0, "Origin")
		for i := 1; i <= 13; i++ {
			origUnit(f, ledger.ItemID(100+i), 0, fmt.Sprintf("W%d", i))
		}
		f.in.Origins[unit] = ledger.DefectOrigin{Item: unit, Items: []ledger.ItemID{18}, At: now}
		f.in.Traces[unit] = []ledger.OriginTrace{{
			Event: 700, Item: unit, Current: true, State: ledger.TraceReady, TracedAt: tracedAt,
			Lines: lines(n),
		}}
		return f
	}
	firstTen := prefix +
		"code trace of fix f000001: " + strings.Join(writers[:6], ", ") + "; " +
		"code trace of fix f000002: " + strings.Join(writers[6:10], ", ")

	t.Run("exactly ten writer items", func(t *testing.T) {
		t.Parallel()
		f := setup(t, 10)
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginConflict, "item/75")
		if c.Text != firstTen {
			t.Errorf("Text = %q, want %q", c.Text, firstTen)
		}
	})

	t.Run("eleven writer items singular truncation", func(t *testing.T) {
		t.Parallel()
		f := setup(t, 11)
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginConflict, "item/75")
		want := firstTen + "; 1 more writer commit"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})

	t.Run("thirteen writer items plural truncation", func(t *testing.T) {
		t.Parallel()
		f := setup(t, 13)
		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		c := jfFindCandidate(t, j, KindOriginConflict, "item/75")
		want := firstTen + "; 3 more writer commits"
		if c.Text != want {
			t.Errorf("Text = %q, want %q", c.Text, want)
		}
	})
}

// TestJudgeOriginsOrderingAndWiring checks candidate sorting and that
// judgeExternal includes judgeOrigins.
func TestJudgeOriginsOrderingAndWiring(t *testing.T) {
	t.Parallel()
	now := origNow()

	t.Run("candidates sorted by kind then key", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		origUnit(f, 90, 0, "Origin unit")
		origUnit(f, 91, 0, "Writer unit")
		for _, id := range []ledger.ItemID{2, 12} {
			origUnit(f, id, int(100+id), fmt.Sprintf("Conflict %d", id))
			origIssue(f, int(100+id), "Bug", fmt.Sprintf("Conflict %d", id))
			f.in.Origins[id] = ledger.DefectOrigin{Item: id, Items: []ledger.ItemID{90}, At: now}
			f.in.Traces[id] = []ledger.OriginTrace{{
				Event: ledger.EventID(500 + int(id)), Item: id, Current: true, State: ledger.TraceReady, TracedAt: now,
				Lines: []ledger.TraceLine{{Fix: "1d0abcd", Commit: "77e1234", Unit: 91, Lines: 6}},
			}}
		}
		origUnit(f, 20, 120, "Unrecorded unit")
		origIssue(f, 120, "Bug", "Unrecorded unit")
		unknown := origUnit(f, 30, 130, "Unknown unit")
		origIssue(f, 130, "Bug", "Unknown unit")
		f.in.Origins[unknown] = ledger.DefectOrigin{Item: unknown, Unknown: "logs incomplete", At: now}
		f.record(unknown, ledger.EventRecord{Event: ledger.EventCreated, At: now})
		f.record(unknown, ledger.EventRecord{Event: ledger.EventSubmitted, At: now.Add(time.Minute)})

		j := judgeOrigins(f.in, newJudgeIndex(f.in))
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		want := []candidateKey{
			{Kind: KindOriginConflict, Key: "item/12"},
			{Kind: KindOriginConflict, Key: "item/2"},
			{Kind: KindOriginUnknown, Key: "item/30"},
			{Kind: KindOriginUnrecorded, Key: "item/20"},
		}
		if got := origKeyList(j.Found); !reflect.DeepEqual(got, want) {
			t.Fatalf("Found keys = %+v, want %+v", got, want)
		}
	})

	t.Run("judgeExternal includes origins", func(t *testing.T) {
		t.Parallel()
		f := newJudgeFixture(now)
		f.in.Rules = &rules.Rules{}
		unit := origUnit(f, 75, 65, "Fix export rounding")
		origIssue(f, 65, "Bug", "Fix export rounding")
		f.record(unit, ledger.EventRecord{Event: ledger.EventCreated})
		j := judgeExternal(f.in)
		if len(j.Frozen) != 0 {
			t.Fatalf("Frozen = %+v, want none", j.Frozen)
		}
		c := jfFindCandidate(t, j, KindOriginUnrecorded, "item/75")
		if c.Text != "Unit 75 (example/app#65 Fix export rounding): bug-fix unit has no introduced-by record" {
			t.Errorf("Text = %q", c.Text)
		}
	})
}
