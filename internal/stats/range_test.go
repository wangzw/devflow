package stats

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

func rangeSetLocal(t *testing.T, loc *time.Location) {
	t.Helper()
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
}

func rangeContains(r dateRange, at time.Time) bool {
	return !at.Before(r.Start) && at.Before(r.End)
}

// TestRangeRules checks the four date range rules, month boundaries, leap years, equal dates, and local day bounds.
func TestRangeRules(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	rangeSetLocal(t, loc)
	day := func(year int, month time.Month, d int) time.Time {
		return time.Date(year, month, d, 0, 0, 0, 0, loc)
	}
	cases := []struct {
		name               string
		from, to           string
		now                time.Time
		wantFrom, wantTo   string
		wantStart, wantEnd time.Time
	}{
		{
			name: "default", now: time.Date(2026, 12, 30, 15, 30, 0, 0, time.UTC),
			wantFrom: "2026-12-01", wantTo: "2026-12-30",
			wantStart: day(2026, 12, 1), wantEnd: day(2026, 12, 31),
		},
		{
			name: "default crosses local midnight", now: time.Date(2026, 12, 30, 16, 30, 0, 0, time.UTC),
			wantFrom: "2026-12-02", wantTo: "2026-12-31",
			wantStart: day(2026, 12, 2), wantEnd: day(2027, 1, 1),
		},
		{
			name: "default at local midnight", now: day(2026, 12, 30),
			wantFrom: "2026-12-01", wantTo: "2026-12-30",
			wantStart: day(2026, 12, 1), wantEnd: day(2026, 12, 31),
		},
		{
			name: "from only", from: "2026-12-01",
			wantFrom: "2026-12-01", wantTo: "2026-12-30",
			wantStart: day(2026, 12, 1), wantEnd: day(2026, 12, 31),
		},
		{
			name: "from only across month", from: "2026-01-31",
			wantFrom: "2026-01-31", wantTo: "2026-03-01",
			wantStart: day(2026, 1, 31), wantEnd: day(2026, 3, 2),
		},
		{
			name: "from only across leap day", from: "2028-01-31",
			wantFrom: "2028-01-31", wantTo: "2028-02-29",
			wantStart: day(2028, 1, 31), wantEnd: day(2028, 3, 1),
		},
		{
			name: "from only across non-leap February", from: "2027-01-31",
			wantFrom: "2027-01-31", wantTo: "2027-03-01",
			wantStart: day(2027, 1, 31), wantEnd: day(2027, 3, 2),
		},
		{
			name: "to only", to: "2026-12-30",
			wantFrom: "2026-12-01", wantTo: "2026-12-30",
			wantStart: day(2026, 12, 1), wantEnd: day(2026, 12, 31),
		},
		{
			name: "to only across month", to: "2026-03-01",
			wantFrom: "2026-01-31", wantTo: "2026-03-01",
			wantStart: day(2026, 1, 31), wantEnd: day(2026, 3, 2),
		},
		{
			name: "to only across leap day", to: "2028-02-29",
			wantFrom: "2028-01-31", wantTo: "2028-02-29",
			wantStart: day(2028, 1, 31), wantEnd: day(2028, 3, 1),
		},
		{
			name: "both", from: "2026-12-03", to: "2026-12-07",
			wantFrom: "2026-12-03", wantTo: "2026-12-07",
			wantStart: day(2026, 12, 3), wantEnd: day(2026, 12, 8),
		},
		{
			name: "equal", from: "2026-12-05", to: "2026-12-05",
			wantFrom: "2026-12-05", wantTo: "2026-12-05",
			wantStart: day(2026, 12, 5), wantEnd: day(2026, 12, 6),
		},
		{
			name: "both cross year", from: "2026-12-20", to: "2027-01-05",
			wantFrom: "2026-12-20", wantTo: "2027-01-05",
			wantStart: day(2026, 12, 20), wantEnd: day(2027, 1, 6),
		},
		{
			name: "both ignore now", from: "2025-01-01", to: "2025-01-02",
			now:      time.Date(2030, 6, 1, 12, 0, 0, 0, loc),
			wantFrom: "2025-01-01", wantTo: "2025-01-02",
			wantStart: day(2025, 1, 1), wantEnd: day(2025, 1, 3),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			project, rng, err := parseQuery("example/app", tc.from, tc.to, tc.now)
			if err != nil {
				t.Fatalf("parseQuery error = %v", err)
			}
			if project != "example/app" {
				t.Errorf("project = %q, want example/app", project)
			}
			if rng.From != tc.wantFrom || rng.To != tc.wantTo {
				t.Errorf("range = %s..%s, want %s..%s", rng.From, rng.To, tc.wantFrom, tc.wantTo)
			}
			if !rng.Start.Equal(tc.wantStart) {
				t.Errorf("Start = %v, want %v", rng.Start, tc.wantStart)
			}
			if !rng.End.Equal(tc.wantEnd) {
				t.Errorf("End = %v, want %v", rng.End, tc.wantEnd)
			}
			if rng.Start.Location() != time.Local || rng.End.Location() != time.Local {
				t.Errorf("range location = %v..%v, want %v", rng.Start.Location(), rng.End.Location(), time.Local)
			}
			if rng.Start.Hour() != 0 || rng.Start.Minute() != 0 || rng.Start.Second() != 0 || rng.Start.Nanosecond() != 0 {
				t.Errorf("Start = %v, want local midnight", rng.Start)
			}
			if rng.End.Hour() != 0 || rng.End.Minute() != 0 || rng.End.Second() != 0 || rng.End.Nanosecond() != 0 {
				t.Errorf("End = %v, want local midnight", rng.End)
			}
			if !rangeContains(rng, tc.wantStart) || !rangeContains(rng, tc.wantEnd.Add(-time.Nanosecond)) {
				t.Errorf("range [%v, %v) does not include its start or last instant", rng.Start, rng.End)
			}
			if rangeContains(rng, tc.wantEnd) || rangeContains(rng, tc.wantStart.Add(-time.Nanosecond)) {
				t.Errorf("range [%v, %v) includes its exclusive end or the instant before start", rng.Start, rng.End)
			}
		})
	}
}

// TestRangeDST checks calendar-day arithmetic across daylight saving transitions.
func TestRangeDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	rangeSetLocal(t, loc)
	local := func(year int, month time.Month, d int) time.Time {
		return time.Date(year, month, d, 0, 0, 0, 0, loc)
	}
	cases := []struct {
		name               string
		from, to           string
		wantFrom, wantTo   string
		wantStart, wantEnd time.Time
		wantDuration       time.Duration
	}{
		{
			name: "spring forward day", from: "2026-03-08", to: "2026-03-08",
			wantFrom: "2026-03-08", wantTo: "2026-03-08",
			wantStart: local(2026, 3, 8), wantEnd: local(2026, 3, 9), wantDuration: 23 * time.Hour,
		},
		{
			name: "fall back day", from: "2026-11-01", to: "2026-11-01",
			wantFrom: "2026-11-01", wantTo: "2026-11-01",
			wantStart: local(2026, 11, 1), wantEnd: local(2026, 11, 2), wantDuration: 25 * time.Hour,
		},
		{
			name: "range crossing spring forward", from: "2026-03-01",
			wantFrom: "2026-03-01", wantTo: "2026-03-30",
			wantStart: local(2026, 3, 1), wantEnd: local(2026, 3, 31), wantDuration: 30*24*time.Hour - time.Hour,
		},
		{
			name: "range crossing fall back", to: "2026-11-20",
			wantFrom: "2026-10-22", wantTo: "2026-11-20",
			wantStart: local(2026, 10, 22), wantEnd: local(2026, 11, 21), wantDuration: 30*24*time.Hour + time.Hour,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rng, err := parseQuery("example/app", tc.from, tc.to, time.Date(2026, 1, 1, 12, 0, 0, 0, loc))
			if err != nil {
				t.Fatalf("parseQuery error = %v", err)
			}
			if rng.From != tc.wantFrom || rng.To != tc.wantTo {
				t.Errorf("range = %s..%s, want %s..%s", rng.From, rng.To, tc.wantFrom, tc.wantTo)
			}
			if !rng.Start.Equal(tc.wantStart) {
				t.Errorf("Start = %v, want %v", rng.Start, tc.wantStart)
			}
			if !rng.End.Equal(tc.wantEnd) {
				t.Errorf("End = %v, want %v", rng.End, tc.wantEnd)
			}
			if got := rng.End.Sub(rng.Start); got != tc.wantDuration {
				t.Errorf("End - Start = %v, want %v", got, tc.wantDuration)
			}
			_, startOffset := rng.Start.Zone()
			_, endOffset := rng.End.Zone()
			if startOffset == endOffset && (tc.name == "spring forward day" || tc.name == "fall back day") {
				t.Errorf("offset did not change across DST: %d", startOffset)
			}
			if rng.Start.Hour() != 0 || rng.End.Hour() != 0 {
				t.Errorf("range bounds = %v..%v, want local midnight", rng.Start, rng.End)
			}
		})
	}
}

// TestRangeInvalid checks invalid projects, dates, and inverted ranges and that the detail names the parameter.
func TestRangeInvalid(t *testing.T) {
	rangeSetLocal(t, time.FixedZone("UTC+8", 8*3600))
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	cases := []struct {
		name       string
		project    string
		from, to   string
		wantDetail []string
	}{
		{name: "empty project", project: "", wantDetail: []string{"project"}},
		{name: "from slashes", project: "example/app", from: "2026/12/01", wantDetail: []string{"from"}},
		{name: "from short month", project: "example/app", from: "2026-1-02", wantDetail: []string{"from"}},
		{name: "from no separators", project: "example/app", from: "20261201", wantDetail: []string{"from"}},
		{name: "from timestamp", project: "example/app", from: "2026-12-01T00:00:00Z", wantDetail: []string{"from"}},
		{name: "from leading space", project: "example/app", from: " 2026-12-01", wantDetail: []string{"from"}},
		{name: "from trailing newline", project: "example/app", from: "2026-12-01\n", wantDetail: []string{"from"}},
		{name: "from letters", project: "example/app", from: "abcd-ef-gh", wantDetail: []string{"from"}},
		{name: "from month zero", project: "example/app", from: "2026-00-10", wantDetail: []string{"from"}},
		{name: "from month thirteen", project: "example/app", from: "2026-13-01", wantDetail: []string{"from"}},
		{name: "from day zero", project: "example/app", from: "2026-12-00", wantDetail: []string{"from"}},
		{name: "from day thirty two", project: "example/app", from: "2026-12-32", wantDetail: []string{"from"}},
		{name: "from non-leap february", project: "example/app", from: "2026-02-29", wantDetail: []string{"from"}},
		{name: "from april thirty first", project: "example/app", from: "2026-04-31", wantDetail: []string{"from"}},
		{name: "to slashes", project: "example/app", to: "2026/12/07", wantDetail: []string{"to"}},
		{name: "to short day", project: "example/app", to: "2026-12-7", wantDetail: []string{"to"}},
		{name: "to impossible calendar", project: "example/app", to: "2027-02-29", wantDetail: []string{"to"}},
		{name: "to month thirteen", project: "example/app", to: "2026-13-01", wantDetail: []string{"to"}},
		{name: "from after to", project: "example/app", from: "2026-12-08", to: "2026-12-07", wantDetail: []string{"from", "to"}},
		{name: "from well after to", project: "example/app", from: "2027-01-01", to: "2026-12-31", wantDetail: []string{"from", "to"}},
		{name: "only from invalid", project: "example/app", from: "2026-02-30", wantDetail: []string{"from"}},
		{name: "only to invalid", project: "example/app", to: "2026-02-30", wantDetail: []string{"to"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := parseQuery(tc.project, tc.from, tc.to, now)
			if err == nil {
				t.Fatal("parseQuery returned nil error")
			}
			code, ok := apperr.CodeOf(err)
			if !ok || code != apperr.InvalidArgument {
				t.Fatalf("error = %v, want invalid-argument", err)
			}
			detail := apperr.Problem(err).Detail
			for _, want := range tc.wantDetail {
				if !strings.Contains(detail, want) {
					t.Errorf("detail = %q, want it to mention %q", detail, want)
				}
			}
		})
	}
}

// TestRangeDSTMidnightGap checks that dates whose local midnight does not exist
// are still valid and that day boundaries start at their first existing instant.
func TestRangeDSTMidnightGap(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatalf("LoadLocation America/Santiago: %v", err)
	}
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatalf("LoadLocation America/Havana: %v", err)
	}
	cases := []struct {
		name               string
		loc                *time.Location
		from, to           string
		now                time.Time
		wantFrom, wantTo   string
		wantStart, wantEnd time.Time
		wantDuration       time.Duration
	}{
		{
			name: "Santiago gap day", loc: santiago,
			from: "2026-09-06", to: "2026-09-06",
			wantFrom: "2026-09-06", wantTo: "2026-09-06",
			wantStart:    time.Date(2026, 9, 6, 1, 0, 0, 0, santiago),
			wantEnd:      time.Date(2026, 9, 7, 0, 0, 0, 0, santiago),
			wantDuration: 23 * time.Hour,
		},
		{
			name: "Santiago day before gap", loc: santiago,
			from: "2026-09-05", to: "2026-09-05",
			wantFrom: "2026-09-05", wantTo: "2026-09-05",
			wantStart:    time.Date(2026, 9, 5, 0, 0, 0, 0, santiago),
			wantEnd:      time.Date(2026, 9, 6, 1, 0, 0, 0, santiago),
			wantDuration: 24 * time.Hour,
		},
		{
			name: "Santiago range ending before gap", loc: santiago,
			to:       "2026-09-05",
			wantFrom: "2026-08-07", wantTo: "2026-09-05",
			wantStart:    time.Date(2026, 8, 7, 0, 0, 0, 0, santiago),
			wantEnd:      time.Date(2026, 9, 6, 1, 0, 0, 0, santiago),
			wantDuration: 30 * 24 * time.Hour,
		},
		{
			name: "Santiago range starting on gap day", loc: santiago,
			from:     "2026-09-06",
			wantFrom: "2026-09-06", wantTo: "2026-10-05",
			wantStart:    time.Date(2026, 9, 6, 1, 0, 0, 0, santiago),
			wantEnd:      time.Date(2026, 10, 6, 0, 0, 0, 0, santiago),
			wantDuration: 29*24*time.Hour + 23*time.Hour,
		},
		{
			name: "Santiago default on gap day", loc: santiago,
			now:      time.Date(2026, 9, 6, 1, 30, 0, 0, santiago),
			wantFrom: "2026-08-08", wantTo: "2026-09-06",
			wantStart:    time.Date(2026, 8, 8, 0, 0, 0, 0, santiago),
			wantEnd:      time.Date(2026, 9, 7, 0, 0, 0, 0, santiago),
			wantDuration: 29*24*time.Hour + 23*time.Hour,
		},
		{
			name: "Havana gap day", loc: havana,
			from: "2026-03-08", to: "2026-03-08",
			wantFrom: "2026-03-08", wantTo: "2026-03-08",
			wantStart:    time.Date(2026, 3, 8, 1, 0, 0, 0, havana),
			wantEnd:      time.Date(2026, 3, 9, 0, 0, 0, 0, havana),
			wantDuration: 23 * time.Hour,
		},
		{
			name: "Havana day before gap", loc: havana,
			from: "2026-03-07", to: "2026-03-07",
			wantFrom: "2026-03-07", wantTo: "2026-03-07",
			wantStart:    time.Date(2026, 3, 7, 0, 0, 0, 0, havana),
			wantEnd:      time.Date(2026, 3, 8, 1, 0, 0, 0, havana),
			wantDuration: 24 * time.Hour,
		},
		{
			name: "Havana range ending before gap", loc: havana,
			to:       "2026-03-07",
			wantFrom: "2026-02-06", wantTo: "2026-03-07",
			wantStart:    time.Date(2026, 2, 6, 0, 0, 0, 0, havana),
			wantEnd:      time.Date(2026, 3, 8, 1, 0, 0, 0, havana),
			wantDuration: 30 * 24 * time.Hour,
		},
		{
			name: "Havana default on gap day", loc: havana,
			now:      time.Date(2026, 3, 8, 1, 30, 0, 0, havana),
			wantFrom: "2026-02-07", wantTo: "2026-03-08",
			wantStart:    time.Date(2026, 2, 7, 0, 0, 0, 0, havana),
			wantEnd:      time.Date(2026, 3, 9, 0, 0, 0, 0, havana),
			wantDuration: 29*24*time.Hour + 23*time.Hour,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rangeSetLocal(t, tc.loc)
			_, rng, err := parseQuery("example/app", tc.from, tc.to, tc.now)
			if err != nil {
				t.Fatalf("parseQuery(%q, %q) error = %v", tc.from, tc.to, err)
			}
			if rng.From != tc.wantFrom || rng.To != tc.wantTo {
				t.Errorf("range = %s..%s, want %s..%s", rng.From, rng.To, tc.wantFrom, tc.wantTo)
			}
			if !rng.Start.Equal(tc.wantStart) {
				t.Errorf("Start = %v, want %v", rng.Start, tc.wantStart)
			}
			if !rng.End.Equal(tc.wantEnd) {
				t.Errorf("End = %v, want %v", rng.End, tc.wantEnd)
			}
			if rng.Start.Location() != tc.loc || rng.End.Location() != tc.loc {
				t.Errorf("range location = %v..%v, want %v", rng.Start.Location(), rng.End.Location(), tc.loc)
			}
			if got := rng.End.Sub(rng.Start); got != tc.wantDuration {
				t.Errorf("End - Start = %v, want %v", got, tc.wantDuration)
			}
			if !rangeContains(rng, tc.wantStart) || !rangeContains(rng, tc.wantEnd.Add(-time.Nanosecond)) {
				t.Errorf("range [%v, %v) does not include its start or last instant", rng.Start, rng.End)
			}
			if rangeContains(rng, tc.wantStart.Add(-time.Nanosecond)) || rangeContains(rng, tc.wantEnd) {
				t.Errorf("range [%v, %v) includes the instant before start or its exclusive end", rng.Start, rng.End)
			}
			if tc.wantStart.Hour() != 0 {
				before := tc.wantStart.Add(-time.Nanosecond).In(tc.loc)
				if before.Day() == tc.wantStart.Day() && before.Month() == tc.wantStart.Month() && before.Year() == tc.wantStart.Year() {
					t.Errorf("Start %v is not the first valid instant of its local day", rng.Start)
				}
			}
		})
	}
}
