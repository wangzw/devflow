package reconcile

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const standInNoticeTable = "stand_in_notices"

type standInNoticeRow struct {
	ID         int64              `gorm:"column:id;primaryKey;autoIncrement"`
	ProjectID  external.ProjectID `gorm:"column:project_id"`
	ItemID     ledger.ItemID      `gorm:"column:item_id"`
	Event      string             `gorm:"column:event"`
	Text       string             `gorm:"column:text"`
	Data       string             `gorm:"column:data"`
	Recipients string             `gorm:"column:recipients"`
	At         time.Time          `gorm:"column:at"`
}

func (standInNoticeRow) TableName() string {
	return standInNoticeTable
}

func standInNoticeTableModule(t testing.TB) core.Module {
	t.Helper()
	return dbtest.Migrations(t, map[string]string{
		"0001_stand_in_notices.sql": `CREATE TABLE stand_in_notices (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    event TEXT NOT NULL,
    text TEXT NOT NULL,
    data TEXT NOT NULL,
    recipients TEXT NOT NULL,
    at DATETIME NOT NULL
);`,
	})
}

type fakeNotifier struct {
	mu             sync.Mutex
	calls          int
	hook           func(tx *gorm.DB, n notify.Notice) error
	shelved        []notify.ShelvedChange
	shelvedErr     error
	shelvedHook    func(tx *gorm.DB)
	shelvedCalls   int
	publishedCalls int
	publishedHook  func()
}

func (f *fakeNotifier) Publish(tx *gorm.DB, n notify.Notice) (int64, error) {
	f.mu.Lock()
	f.calls++
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		if err := hook(tx, n); err != nil {
			return 0, err
		}
	}
	recipients := n.Recipients
	if recipients == nil {
		recipients = []session.SessionID{}
	}
	encoded, err := json.Marshal(recipients)
	if err != nil {
		return 0, err
	}
	row := standInNoticeRow{
		ProjectID:  n.Project,
		ItemID:     n.Item,
		Event:      n.Event,
		Text:       n.Text,
		Data:       string(n.Data),
		Recipients: string(encoded),
		At:         n.At,
	}
	if err := tx.Create(&row).Error; err != nil {
		return 0, err
	}
	return row.ID, nil
}

func (f *fakeNotifier) Published() {
	f.mu.Lock()
	f.publishedCalls++
	hook := f.publishedHook
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
}

func (f *fakeNotifier) publishedCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.publishedCalls
}

func (f *fakeNotifier) setPublishedHook(hook func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.publishedHook = hook
}

func (f *fakeNotifier) SetAnomalyStates(notify.AnomalyStates) {}

func (f *fakeNotifier) ReadStates(tx *gorm.DB) ([]notify.ReadState, error) {
	return []notify.ReadState{}, nil
}

func (f *fakeNotifier) Shelved(tx *gorm.DB) ([]notify.ShelvedChange, error) {
	f.mu.Lock()
	f.shelvedCalls++
	changes := append([]notify.ShelvedChange(nil), f.shelved...)
	err := f.shelvedErr
	hook := f.shelvedHook
	f.mu.Unlock()
	if hook != nil {
		hook(tx)
	}
	if err != nil {
		return nil, err
	}
	return changes, nil
}

func (f *fakeNotifier) setShelved(changes ...notify.ShelvedChange) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shelved = append([]notify.ShelvedChange(nil), changes...)
}

func (f *fakeNotifier) setShelvedErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shelvedErr = err
}

func (f *fakeNotifier) setShelvedHook(hook func(tx *gorm.DB)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shelvedHook = hook
}

func (f *fakeNotifier) shelvedCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shelvedCalls
}

func (f *fakeNotifier) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeNotifier) setHook(hook func(tx *gorm.DB, n notify.Notice) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hook = hook
}

func loadStandInNotices(t *testing.T, db *gorm.DB) []standInNoticeRow {
	t.Helper()
	var rows []standInNoticeRow
	if err := db.Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("load stand-in notices: %v", err)
	}
	return rows
}

func noticeRowRecipients(t *testing.T, row standInNoticeRow) []session.SessionID {
	t.Helper()
	var recipients []session.SessionID
	if err := json.Unmarshal([]byte(row.Recipients), &recipients); err != nil {
		t.Fatalf("decode notice recipients %q: %v", row.Recipients, err)
	}
	return recipients
}

func noticeRowDataIDs(t *testing.T, row standInNoticeRow) []int64 {
	t.Helper()
	var data struct {
		Anomalies []int64 `json:"anomalies"`
	}
	if err := json.Unmarshal([]byte(row.Data), &data); err != nil {
		t.Fatalf("decode notice data %q: %v", row.Data, err)
	}
	return data.Anomalies
}

func noticeTestItem(id ledger.ItemID) *ledger.ItemID {
	return &id
}

// TestNoticeMergesAndSplits checks anomalies merge by project, kind and recipients while differing groups split.
func TestNoticeMergesAndSplits(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	anomalies := []Anomaly{
		{ID: 5, Project: 1, Kind: KindOverdue, Item: noticeTestItem(10), Text: "A", Recipients: []session.SessionID{3, 1}},
		{ID: 9, Project: 1, Kind: KindOverdue, Item: noticeTestItem(10), Text: "B", Recipients: []session.SessionID{1, 3}},
		{ID: 12, Project: 1, Kind: KindOverdue, Item: noticeTestItem(11), Text: "C", Recipients: []session.SessionID{2}},
		{ID: 15, Project: 1, Kind: KindOverdue, Text: "D", Recipients: []session.SessionID{1, 3}},
		{ID: 20, Project: 1, Kind: KindRefLeftBehind, Item: noticeTestItem(12), Text: "E", Recipients: []session.SessionID{1, 3}},
		{ID: 30, Project: 1, Kind: KindOverdue, Text: "empty", Recipients: nil},
		{ID: 31, Project: 1, Kind: KindOverdue, Text: "zero", Recipients: []session.SessionID{0}},
	}

	notices, err := prepareNotices(now, anomalies)
	if err != nil {
		t.Fatalf("prepareNotices: %v", err)
	}
	if len(notices) != 3 {
		t.Fatalf("got %d notices, want 3: %+v", len(notices), notices)
	}

	first := notices[0]
	if first.Notice.Project != 1 || first.Notice.Item != 0 {
		t.Errorf("first notice project=%d item=%d, want 1 and 0", first.Notice.Project, first.Notice.Item)
	}
	if first.Notice.Event != notify.EventAnomaly {
		t.Errorf("first notice event = %q, want %q", first.Notice.Event, notify.EventAnomaly)
	}
	if got, want := first.Notice.Text, "5  A\n9  B\n15  D"; got != want {
		t.Errorf("first notice text = %q, want %q", got, want)
	}
	if got, want := string(first.Notice.Data), `{"anomalies":[5,9,15]}`; got != want {
		t.Errorf("first notice data = %s, want %s", got, want)
	}
	if !slices.Equal(first.Notice.Recipients, []session.SessionID{1, 3}) {
		t.Errorf("first notice recipients = %v, want [1 3]", first.Notice.Recipients)
	}
	if !first.Notice.At.Equal(now) {
		t.Errorf("first notice at = %v, want %v", first.Notice.At, now)
	}
	if !slices.Equal(first.IDs, []AnomalyID{5, 9, 15}) {
		t.Errorf("first notice IDs = %v, want [5 9 15]", first.IDs)
	}

	second := notices[1]
	if second.Notice.Item != 11 || !slices.Equal(second.IDs, []AnomalyID{12}) {
		t.Errorf("second notice item=%d IDs=%v, want 11 and [12]", second.Notice.Item, second.IDs)
	}
	if got, want := second.Notice.Text, "12  C"; got != want {
		t.Errorf("second notice text = %q, want %q", got, want)
	}
	if !slices.Equal(second.Notice.Recipients, []session.SessionID{2}) {
		t.Errorf("second notice recipients = %v, want [2]", second.Notice.Recipients)
	}

	third := notices[2]
	if third.Notice.Item != 12 || !slices.Equal(third.IDs, []AnomalyID{20}) {
		t.Errorf("third notice item=%d IDs=%v, want 12 and [20]", third.Notice.Item, third.IDs)
	}
	if got, want := string(third.Notice.Data), `{"anomalies":[20]}`; got != want {
		t.Errorf("third notice data = %s, want %s", got, want)
	}
}

// TestNoticeSplitsProjectsAndSkipsEmptyRecipients checks notices split across projects and skip anomalies without recipients.
func TestNoticeSplitsProjectsAndSkipsEmptyRecipients(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 7, 9, 0, 0, 0, time.UTC)
	anomalies := []Anomaly{
		{ID: 1, Project: 1, Kind: KindOverdue, Text: "a", Recipients: []session.SessionID{4}},
		{ID: 2, Project: 2, Kind: KindOverdue, Text: "b", Recipients: []session.SessionID{4}},
		{ID: 3, Project: 2, Kind: KindOverdue, Text: "c", Recipients: []session.SessionID{4}},
	}
	notices, err := prepareNotices(now, anomalies)
	if err != nil {
		t.Fatalf("prepareNotices: %v", err)
	}
	if len(notices) != 2 {
		t.Fatalf("got %d notices, want 2: %+v", len(notices), notices)
	}
	if notices[0].Notice.Project != 1 || !slices.Equal(notices[0].IDs, []AnomalyID{1}) {
		t.Errorf("first notice project=%d IDs=%v, want 1 [1]", notices[0].Notice.Project, notices[0].IDs)
	}
	if notices[1].Notice.Project != 2 || !slices.Equal(notices[1].IDs, []AnomalyID{2, 3}) {
		t.Errorf("second notice project=%d IDs=%v, want 2 [2 3]", notices[1].Notice.Project, notices[1].IDs)
	}

	empty, err := prepareNotices(now, []Anomaly{
		{ID: 4, Project: 1, Kind: KindOverdue, Text: "x"},
		{ID: 5, Project: 1, Kind: KindIssueUnrecorded, Text: "y", Recipients: []session.SessionID{}},
	})
	if err != nil {
		t.Fatalf("prepareNotices empty: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("notices with empty recipients = %+v, want none", empty)
	}
}

// TestNoticeItemSelection checks a merged notice names an item only when every anomaly in it belongs to the same item.
func TestNoticeItemSelection(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		anomalies []Anomaly
		want      ledger.ItemID
	}{
		{
			name:      "single item",
			anomalies: []Anomaly{{ID: 1, Item: noticeTestItem(7)}},
			want:      7,
		},
		{
			name:      "same item",
			anomalies: []Anomaly{{ID: 1, Item: noticeTestItem(7)}, {ID: 2, Item: noticeTestItem(7)}},
			want:      7,
		},
		{
			name:      "no item",
			anomalies: []Anomaly{{ID: 1}},
			want:      0,
		},
		{
			name:      "mixed item and no item",
			anomalies: []Anomaly{{ID: 1, Item: noticeTestItem(7)}, {ID: 2}},
			want:      0,
		},
		{
			name:      "different items",
			anomalies: []Anomaly{{ID: 1, Item: noticeTestItem(7)}, {ID: 2, Item: noticeTestItem(8)}},
			want:      0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := noticeItem(tc.anomalies); got != tc.want {
				t.Errorf("noticeItem = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestNoticeDataKeepsAllIDsWithLongText checks notice data keeps every anomaly ID even when the text is long.
func TestNoticeDataKeepsAllIDsWithLongText(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 7, 10, 0, 0, 0, time.UTC)
	anomalies := make([]Anomaly, 0, 40)
	ids := make([]int64, 0, 40)
	lines := make([]string, 0, 40)
	for i := 1; i <= 40; i++ {
		text := fmt.Sprintf("anomaly %d %s", i, strings.Repeat("long text", 500))
		anomalies = append(anomalies, Anomaly{
			ID:         AnomalyID(i),
			Project:    1,
			Kind:       KindOverdue,
			Text:       text,
			Recipients: []session.SessionID{1},
		})
		ids = append(ids, int64(i))
		lines = append(lines, fmt.Sprintf("%d  %s", i, text))
	}
	notices, err := prepareNotices(now, anomalies)
	if err != nil {
		t.Fatalf("prepareNotices: %v", err)
	}
	if len(notices) != 1 {
		t.Fatalf("got %d notices, want 1", len(notices))
	}
	if got := notices[0].Notice.Text; got != strings.Join(lines, "\n") {
		t.Errorf("notice text was truncated or reordered: %d bytes, want %d", len(got), len(strings.Join(lines, "\n")))
	}
	var data struct {
		Anomalies []int64 `json:"anomalies"`
	}
	if err := json.Unmarshal(notices[0].Notice.Data, &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if !slices.Equal(data.Anomalies, ids) {
		t.Errorf("data anomalies = %v, want %v", data.Anomalies, ids)
	}
}
