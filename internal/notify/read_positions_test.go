package notify

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

type notifyReadPosition struct {
	Acked     int64      `gorm:"column:acked"`
	Offered   int64      `gorm:"column:offered"`
	QueriedAt *time.Time `gorm:"column:queried_at"`
}

func readNotifyPosition(t *testing.T, db *gorm.DB, id session.SessionID) (notifyReadPosition, bool) {
	t.Helper()
	var rows []notifyReadPosition
	if err := db.Raw(
		`SELECT acked, offered, queried_at FROM notify_reads WHERE session_id = ?`,
		int64(id),
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read notify_reads for session %d: %v", id, err)
	}
	if len(rows) == 0 {
		return notifyReadPosition{}, false
	}
	return rows[0], true
}

func requireNotifyReadPosition(t *testing.T, db *gorm.DB, id session.SessionID, wantAcked, wantOffered int64) notifyReadPosition {
	t.Helper()
	got, ok := readNotifyPosition(t, db, id)
	if !ok {
		t.Fatalf("notify_reads has no row for session %d, want acked %d offered %d", id, wantAcked, wantOffered)
	}
	if got.Acked != wantAcked || got.Offered != wantOffered {
		t.Fatalf("notify_reads[%d] = acked %d offered %d, want acked %d offered %d",
			id, got.Acked, got.Offered, wantAcked, wantOffered)
	}
	return got
}

func seedReadPositionNotification(t *testing.T, f *eventsToolFixture, number int64, createdAt time.Time, ids ...session.SessionID) int64 {
	t.Helper()
	if createdAt.IsZero() {
		createdAt = f.clock.Now()
	}
	got, err := insertPageRow(f.db, pageInsert{
		Number:     number,
		Event:      recipients.EventUnitLanded,
		Text:       fmt.Sprintf("notification %d", number),
		At:         createdAt,
		CreatedAt:  createdAt,
		Recipients: ids,
	}, f.clock.Now())
	if err != nil {
		t.Fatalf("seed notification %d: %v", number, err)
	}
	if got != number {
		t.Fatalf("seeded notification returned number %d, want %d", got, number)
	}
	return got
}

func TestReadPositionsOmittedAndExplicitZero(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	seedReadPositionNotification(t, f, 45, time.Time{}, 1)
	seedReadPositionNotification(t, f, 50, time.Time{}, 1)
	seedReadPositionNotification(t, f, 65, time.Time{}, 1)

	all := f.query(t, notifyEventsInput{})
	if got := eventsToolNumbers(all); !slices.Equal(got, []int64{45, 50, 65}) {
		t.Fatalf("omitted after numbers = %v, want [45 50 65]", got)
	}
	if all.Reset || all.Last == nil || *all.Last != 65 || all.More != nil {
		t.Fatalf("omitted after = reset %v last %v more %v, want false/65/absent", all.Reset, all.Last, all.More)
	}
	requireNotifyReadPosition(t, f.db, 1, 0, 65)

	after := f.events(t, 50)
	if got := eventsToolNumbers(after); !slices.Equal(got, []int64{65}) {
		t.Fatalf("after=50 numbers = %v, want [65]", got)
	}
	if after.Reset || after.Last == nil || *after.Last != 65 || after.More != nil {
		t.Fatalf("after=50 = reset %v last %v more %v, want false/65/absent", after.Reset, after.Last, after.More)
	}
	requireNotifyReadPosition(t, f.db, 1, 50, 65)

	resumed := f.query(t, notifyEventsInput{})
	if got := eventsToolNumbers(resumed); !slices.Equal(got, []int64{65}) {
		t.Fatalf("omitted after from acked=50 numbers = %v, want [65]", got)
	}
	if resumed.Reset || resumed.Last == nil || *resumed.Last != 65 || resumed.More != nil {
		t.Fatalf("omitted after from acked = reset %v last %v more %v, want false/65/absent",
			resumed.Reset, resumed.Last, resumed.More)
	}
	requireNotifyReadPosition(t, f.db, 1, 50, 65)

	explicitZero := f.events(t, 0)
	if got := eventsToolNumbers(explicitZero); !slices.Equal(got, []int64{45, 50, 65}) {
		t.Fatalf("explicit after=0 numbers = %v, want all three", got)
	}
	if explicitZero.Reset || explicitZero.Last == nil || *explicitZero.Last != 65 || explicitZero.More != nil {
		t.Fatalf("explicit after=0 = reset %v last %v more %v, want false/65/absent",
			explicitZero.Reset, explicitZero.Last, explicitZero.More)
	}
	requireNotifyReadPosition(t, f.db, 1, 50, 65)
}

func TestReadPositionsAdoptionBoundaries(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedGaps := func(t *testing.T, f *eventsToolFixture) {
		t.Helper()
		seedReadPositionNotification(t, f, 45, start, 1)
		seedReadPositionNotification(t, f, 50, start, 1)
		seedReadPositionNotification(t, f, 65, start, 1)
	}

	t.Run("after below acked is adopted and acked does not decrease", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		seedGaps(t, f)
		seedNotifyRead(t, f.db, 1, 50, 65, nil)

		out := f.events(t, 10)
		if got := eventsToolNumbers(out); !slices.Equal(got, []int64{45, 50, 65}) {
			t.Fatalf("after=10 below acked numbers = %v, want [45 50 65]", got)
		}
		if out.Reset || out.Last == nil || *out.Last != 65 {
			t.Fatalf("after=10 below acked = reset %v last %v, want false/65", out.Reset, out.Last)
		}
		requireNotifyReadPosition(t, f.db, 1, 50, 65)
	})

	t.Run("after equal offered is adopted", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		seedGaps(t, f)
		seedNotifyRead(t, f.db, 1, 45, 65, nil)

		out := f.events(t, 65)
		if len(out.Notifications) != 0 {
			t.Fatalf("after=offered returned %v, want empty", eventsToolNumbers(out))
		}
		if out.Reset || out.Last != nil || out.More != nil {
			t.Fatalf("after=offered = reset %v last %v more %v, want false/absent/absent",
				out.Reset, out.Last, out.More)
		}
		requireNotifyReadPosition(t, f.db, 1, 65, 65)
	})

	t.Run("after offered plus one resets", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		seedGaps(t, f)
		seedNotifyRead(t, f.db, 1, 45, 65, nil)

		out := f.events(t, 66)
		if got := eventsToolNumbers(out); !slices.Equal(got, []int64{50, 65}) {
			t.Fatalf("after=offered+1 returned %v, want [50 65] from acked 45", got)
		}
		if !out.Reset || out.Last == nil || *out.Last != 65 || out.More != nil {
			t.Fatalf("after=offered+1 = reset %v last %v more %v, want true/65/absent",
				out.Reset, out.Last, out.More)
		}
		if !bytes.Contains(eventsToolMarshal(t, out), []byte(`"reset":true`)) {
			t.Error("after=offered+1 response did not encode reset:true")
		}
		requireNotifyReadPosition(t, f.db, 1, 45, 65)
	})

	t.Run("number gaps and exact start and end boundaries", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		seedGaps(t, f)
		seedNotifyRead(t, f.db, 1, 0, 65, nil)

		for _, tc := range []struct {
			after     int64
			want      []int64
			wantAcked int64
		}{
			{after: 0, want: []int64{45, 50, 65}, wantAcked: 0},
			{after: 45, want: []int64{50, 65}, wantAcked: 45},
			{after: 49, want: []int64{50, 65}, wantAcked: 49},
			{after: 50, want: []int64{65}, wantAcked: 50},
			{after: 64, want: []int64{65}, wantAcked: 64},
			{after: 65, want: nil, wantAcked: 65},
		} {
			out := f.events(t, tc.after)
			if got := eventsToolNumbers(out); !slices.Equal(got, tc.want) {
				t.Errorf("after=%d numbers = %v, want %v", tc.after, got, tc.want)
			}
			if out.Reset {
				t.Errorf("after=%d reset = true, want adopted", tc.after)
			}
			if len(tc.want) > 0 {
				if out.Last == nil || *out.Last != tc.want[len(tc.want)-1] {
					t.Errorf("after=%d last = %v, want %d", tc.after, out.Last, tc.want[len(tc.want)-1])
				}
			} else if out.Last != nil {
				t.Errorf("after=%d last = %d, want absent for empty page", tc.after, *out.Last)
			}
			requireNotifyReadPosition(t, f.db, 1, tc.wantAcked, 65)
		}
	})
}

func TestReadPositionsResetWithCandidatesAndRetry(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	first := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	second := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	third := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	if first != 1 || second != 2 || third != 3 {
		t.Fatalf("initial numbers = %d, %d, %d, want 1, 2, 3", first, second, third)
	}
	all := f.query(t, notifyEventsInput{})
	if got := eventsToolNumbers(all); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("initial omitted query numbers = %v, want [1 2 3]", got)
	}
	adopted := f.events(t, 1)
	if got := eventsToolNumbers(adopted); !slices.Equal(got, []int64{2, 3}) {
		t.Fatalf("after=1 numbers = %v, want [2 3]", got)
	}
	requireNotifyReadPosition(t, f.db, 1, 1, 3)

	fourth := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	fifth := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	beyond := seedReadPositionNotification(t, f, 12, time.Time{}, 1)
	if fourth != 4 || fifth != 5 || beyond != 12 {
		t.Fatalf("later numbers = %d, %d, %d, want 4, 5, 12", fourth, fifth, beyond)
	}

	reset := f.events(t, 10)
	if got := eventsToolNumbers(reset); !slices.Equal(got, []int64{2, 3, 4, 5}) {
		t.Fatalf("after=10 reset numbers = %v, want [2 3 4 5] only below after", got)
	}
	if !reset.Reset || reset.Last == nil || *reset.Last != 5 {
		t.Fatalf("after=10 reset/last = %v/%v, want true/5", reset.Reset, reset.Last)
	}
	if reset.More == nil || !*reset.More {
		t.Fatalf("after=10 more = %v, want true for notification %d beyond the reset bound", reset.More, beyond)
	}
	requireNotifyReadPosition(t, f.db, 1, 1, 5)

	retry := f.events(t, 10)
	if got := eventsToolNumbers(retry); !slices.Equal(got, []int64{2, 3, 4, 5}) {
		t.Fatalf("retried after=10 reset numbers = %v, want [2 3 4 5]", got)
	}
	if !retry.Reset || retry.Last == nil || *retry.Last != 5 || retry.More == nil || !*retry.More {
		t.Fatalf("retried after=10 = reset %v last %v more %v, want true/5/true",
			retry.Reset, retry.Last, retry.More)
	}
	if !bytes.Equal(eventsToolMarshal(t, reset), eventsToolMarshal(t, retry)) {
		t.Errorf("retried reset response differs: first %s retry %s",
			eventsToolMarshal(t, reset), eventsToolMarshal(t, retry))
	}
	requireNotifyReadPosition(t, f.db, 1, 1, 5)
}

func TestReadPositionsResetWithoutCandidatesCrossesAfter(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	first := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	if first != 1 {
		t.Fatalf("first notification = %d, want 1", first)
	}
	f.query(t, notifyEventsInput{})
	f.events(t, first)
	requireNotifyReadPosition(t, f.db, 1, 1, 1)

	second := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	if second != 2 {
		t.Fatalf("second notification = %d, want 2", second)
	}
	reset := f.events(t, second)
	if got := eventsToolNumbers(reset); !slices.Equal(got, []int64{second}) {
		t.Fatalf("after=%d without candidates returned %v, want [%d]", second, got, second)
	}
	if !reset.Reset || reset.Last == nil || *reset.Last != second || reset.More != nil {
		t.Fatalf("after=%d without candidates = reset %v last %v more %v, want true/%d/absent",
			second, reset.Reset, reset.Last, reset.More, second)
	}
	requireNotifyReadPosition(t, f.db, 1, 1, 2)

	adopted := f.events(t, second)
	if len(adopted.Notifications) != 0 {
		t.Fatalf("retried after=%d returned %v, want empty", second, eventsToolNumbers(adopted))
	}
	if adopted.Reset || adopted.Last != nil || adopted.More != nil {
		t.Fatalf("retried after=%d = reset %v last %v more %v, want adopted/empty",
			second, adopted.Reset, adopted.Last, adopted.More)
	}
	requireNotifyReadPosition(t, f.db, 1, 2, 2)
}

func TestReadPositionsEmptyReset(t *testing.T) {
	t.Parallel()

	t.Run("session without row", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")

		out := f.events(t, 50)
		if got := string(eventsToolMarshal(t, out)); got != `{"notifications":[],"reset":true,"wake":false}` {
			t.Fatalf("empty reset response = %s, want empty with reset", got)
		}
		if out.Last != nil || out.More != nil || !out.Reset || len(out.Notifications) != 0 {
			t.Errorf("empty reset = last %v more %v reset %v notifications %d, want absent/absent/true/0",
				out.Last, out.More, out.Reset, len(out.Notifications))
		}
		requireNotifyReadPosition(t, f.db, 1, 0, 0)
	})

	t.Run("existing row keeps acked and offered", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		seedNotifyRead(t, f.db, 1, 3, 5, nil)

		out := f.events(t, 50)
		if !out.Reset || out.Last != nil || out.More != nil || len(out.Notifications) != 0 {
			t.Fatalf("empty reset with existing row = reset %v last %v more %v notifications %d",
				out.Reset, out.Last, out.More, len(out.Notifications))
		}
		requireNotifyReadPosition(t, f.db, 1, 3, 5)
	})
}

func TestReadPositionsResetPaginationMore(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	for i := range 105 {
		f.seed(t, eventsToolSeed{
			Text:       fmt.Sprintf("reset-page-%03d", i),
			Recipients: []session.SessionID{1},
		})
	}

	first := f.events(t, 200)
	if len(first.Notifications) != 100 {
		t.Fatalf("reset first page returned %d notifications, want 100", len(first.Notifications))
	}
	if got := eventsToolNumbers(first)[:3]; !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("reset first page starts with %v, want [1 2 3]", got)
	}
	if !first.Reset || first.Last == nil || *first.Last != 100 || first.More == nil || !*first.More {
		t.Fatalf("reset first page = reset %v last %v more %v, want true/100/true",
			first.Reset, first.Last, first.More)
	}
	if !bytes.Contains(eventsToolMarshal(t, first), []byte(`"reset":true`)) {
		t.Error("reset first page response missing reset:true")
	}
	requireNotifyReadPosition(t, f.db, 1, 0, 100)

	second := f.events(t, *first.Last)
	if got := eventsToolNumbers(second); !slices.Equal(got, []int64{101, 102, 103, 104, 105}) {
		t.Fatalf("second page numbers = %v, want [101..105]", got)
	}
	if second.Reset || second.Last == nil || *second.Last != 105 || second.More != nil {
		t.Fatalf("second page = reset %v last %v more %v, want false/105/absent",
			second.Reset, second.Last, second.More)
	}
	if bytes.Contains(eventsToolMarshal(t, second), []byte(`"reset"`)) {
		t.Error("adopted second page response contains reset, want omitted")
	}
	requireNotifyReadPosition(t, f.db, 1, 100, 105)
}

func TestReadPositionsRetentionDeletionStillAdopted(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	oldAt := f.clock.Now().Add(-2 * time.Hour)
	first := seedReadPositionNotification(t, f, 1, oldAt, 1)
	second := seedReadPositionNotification(t, f, 2, f.clock.Now(), 1)
	third := seedReadPositionNotification(t, f, 3, f.clock.Now(), 1)
	if first != 1 || second != 2 || third != 3 {
		t.Fatalf("seeded numbers = %d, %d, %d, want 1, 2, 3", first, second, third)
	}

	all := f.query(t, notifyEventsInput{})
	if got := eventsToolNumbers(all); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("initial numbers = %v, want [1 2 3]", got)
	}
	if all.Reset || all.Last == nil || *all.Last != 3 {
		t.Fatalf("initial query = reset %v last %v, want false/3", all.Reset, all.Last)
	}
	requireNotifyReadPosition(t, f.db, 1, 0, 3)

	if err := f.mod.deleteExpired(t.Context()); err != nil {
		t.Fatalf("delete expired notifications: %v", err)
	}
	var remaining []int64
	if err := f.db.Raw(`SELECT number FROM notifications ORDER BY number`).Scan(&remaining).Error; err != nil {
		t.Fatalf("read remaining notifications: %v", err)
	}
	if !slices.Equal(remaining, []int64{2, 3}) {
		t.Fatalf("notifications after retention = %v, want [2 3]", remaining)
	}

	out := f.events(t, 1)
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{2, 3}) {
		t.Fatalf("after deleted number 1 returned %v, want [2 3]", got)
	}
	if out.Reset || out.Last == nil || *out.Last != 3 || out.More != nil {
		t.Fatalf("after deleted number 1 = reset %v last %v more %v, want adopted/3/absent",
			out.Reset, out.Last, out.More)
	}
	requireNotifyReadPosition(t, f.db, 1, 1, 3)
}

func TestReadPositionsDoesNotDependOnChangelog(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	first := f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})

	var tables []struct {
		Name string `gorm:"column:name"`
	}
	if err := f.db.Raw(
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'changelog_entries' ORDER BY name`,
	).Scan(&tables).Error; err != nil {
		t.Fatalf("list changelog tables: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("no changelog_entries table found in query fixture")
	}
	for _, table := range tables {
		if err := f.db.Exec(fmt.Sprintf(`ALTER TABLE "%s" RENAME TO "%s_off"`, table.Name, table.Name)).Error; err != nil {
			t.Fatalf("rename changelog table %s: %v", table.Name, err)
		}
	}
	defer func() {
		for _, table := range tables {
			if err := f.db.Exec(fmt.Sprintf(`ALTER TABLE "%s_off" RENAME TO "%s"`, table.Name, table.Name)).Error; err != nil {
				t.Errorf("restore changelog table %s: %v", table.Name, err)
			}
		}
	}()
	f.mod.changelogLog = nil
	f.mod.changelogStarter = nil

	out := f.events(t, 0)
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{first}) {
		t.Fatalf("query without changelog tables returned %v, want [%d]", got, first)
	}
	if out.Reset || out.Last == nil || *out.Last != first || out.More != nil {
		t.Fatalf("query without changelog tables = reset %v last %v more %v, want adopted/%d/absent",
			out.Reset, out.Last, out.More, first)
	}
	requireNotifyReadPosition(t, f.db, 1, 0, first)
}

func TestReadPositionsWokenDoesNotChangePositions(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	for range 5 {
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	}
	seedNotifyRead(t, f.db, 1, 2, 5, nil)

	out := f.query(t, notifyEventsInput{Woken: wokenPtr(7)})
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{3, 4, 5}) {
		t.Fatalf("woken query numbers = %v, want [3 4 5]", got)
	}
	if out.Reset || out.Last == nil || *out.Last != 5 || out.More != nil {
		t.Fatalf("woken query = reset %v last %v more %v, want adopted/5/absent",
			out.Reset, out.Last, out.More)
	}
	requireNotifyReadPosition(t, f.db, 1, 2, 5)
}

func TestReadPositionsFailedQueryPreservesExistingRow(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	for range 3 {
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
	}
	queriedAt := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	seedNotifyRead(t, f.db, 1, 2, 40, &queriedAt)
	if err := f.db.Exec(
		`CREATE TRIGGER fail_read_positions BEFORE UPDATE ON notify_reads
		BEGIN SELECT RAISE(ABORT, 'notify_reads update refused'); END`,
	).Error; err != nil {
		t.Fatalf("create notify_reads trigger: %v", err)
	}

	if _, err := f.mod.events(t.Context(), notifyEventsInput{After: afterPtr(50)}); err == nil {
		t.Fatal("notify.events succeeded despite failing notify_reads update")
	}
	got := requireNotifyReadPosition(t, f.db, 1, 2, 40)
	if got.QueriedAt == nil || !got.QueriedAt.Equal(queriedAt) {
		t.Errorf("queried_at after failed query = %v, want unchanged %v", got.QueriedAt, queriedAt)
	}
}

func TestReadStatesFiltersMarkerRow(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.session.setSessions(
		session.Session{ID: 1, Name: "engineer-1"},
		session.Session{ID: 2, Name: "architect"},
	)
	markerAt := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	seedNotifyRead(t, f.db, 0, 0, 99, &markerAt)
	seedNotifyRead(t, f.db, 1, 0, 0, nil)

	reads, err := readNotifyReads(f.db)
	if err != nil {
		t.Fatalf("readNotifyReads: %v", err)
	}
	if _, ok := reads[0]; ok {
		t.Error("readNotifyReads included the session_id=0 marker row")
	}
	rows, err := readNotifyReadRows(f.db)
	if err != nil {
		t.Fatalf("readNotifyReadRows: %v", err)
	}
	if _, ok := rows[0]; ok {
		t.Error("readNotifyReadRows included the session_id=0 marker row")
	}

	states, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	if len(states) != 2 {
		t.Fatalf("ReadStates returned %d states, want 2", len(states))
	}
	for _, state := range states {
		if state.Session == 0 {
			t.Error("ReadStates exposed the session_id=0 marker row")
		}
	}

	var markers int64
	if err := f.db.Raw(`SELECT COUNT(*) FROM notify_reads WHERE session_id = 0`).Scan(&markers).Error; err != nil {
		t.Fatalf("count marker: %v", err)
	}
	if markers != 1 {
		t.Errorf("marker rows after ReadStates = %d, want unchanged 1", markers)
	}
}
