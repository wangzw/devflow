package reconcile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var checkBase = time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)

const checkEmptyRulesYAML = `status-labels: []
within: []
previous: []
issue-state: []
`

const checkOrderRulesYAML = `status-labels: []
within: []
previous:
  - {event: started, kind: unit, previous: [dispatched], tell: [owner]}
issue-state: []
`

type checkFixture struct {
	db       *gorm.DB
	led      *fakeLedger
	ext      *fakeExternal
	notifier *fakeNotifier
	sessions *fakeSessions
	svc      *service
	now      time.Time
}

func newCheckFixture(t *testing.T, now time.Time, opts Options) *checkFixture {
	t.Helper()
	db := dbtest.Open(t, Module(Options{}), standInNoticeTableModule(t))
	return newCheckFixtureOnDB(t, db, now, opts)
}

func newCheckFixtureOnDB(t *testing.T, db *gorm.DB, now time.Time, opts Options) *checkFixture {
	t.Helper()
	led := newFakeLedger()
	ext := newFakeExternal()
	if opts.Clock == nil {
		opts.Clock = testclock.New(now)
	}
	sessions := newFakeSessions()
	svc := newService(db, ext, led, sessions, opts)
	notifier := &fakeNotifier{}
	svc.notifier = notifier
	return &checkFixture{
		db:       db,
		led:      led,
		ext:      ext,
		notifier: notifier,
		sessions: sessions,
		svc:      svc,
		now:      now,
	}
}

func checkEmptyRules(t *testing.T) *rules.Rules {
	t.Helper()
	parsed, err := rules.Parse([]byte(checkEmptyRulesYAML))
	if err != nil {
		t.Fatalf("parse empty rules: %v", err)
	}
	return parsed
}

func checkOrderRules(t *testing.T) *rules.Rules {
	t.Helper()
	parsed, err := rules.Parse([]byte(checkOrderRulesYAML))
	if err != nil {
		t.Fatalf("parse order rules: %v", err)
	}
	return parsed
}

func (f *checkFixture) addProject(id external.ProjectID, name string) external.Project {
	project := external.Project{
		ID:           id,
		Name:         name,
		Target:       "main",
		Baseline:     "base",
		RegisteredAt: f.now.Add(-48 * time.Hour),
	}
	f.ext.putProject(project)
	return project
}

func checkReadAt(at time.Time) map[external.Source]time.Time {
	return map[external.Source]time.Time{
		external.SourceGitHub: at,
		external.SourceRemote: at,
		external.SourceClone:  at,
	}
}

func checkBranchPlace(name, commit string, changedAt time.Time) external.Branch {
	return external.Branch{
		Name: name,
		Places: []external.Place{{
			Remote:    true,
			Commit:    commit,
			ChangedAt: changedAt,
		}},
	}
}

func (f *checkFixture) addSubmittedUnit(id, parent ledger.ItemID, owner, assignee session.SessionID, branch, baseCommit string, eventBase ledger.EventID) ledger.RegisteredBranch {
	item := ledger.Item{
		ID:       id,
		Parent:   parent,
		Project:  1,
		Kind:     ledger.KindUnit,
		Title:    fmt.Sprintf("unit %d", id),
		Branch:   branch,
		Owner:    owner,
		Assignee: assignee,
		Status:   ledger.EventSubmitted,
	}
	f.led.putItem(item)
	f.led.putEvents(id,
		ledger.EventRecord{ID: eventBase, Item: id, Event: ledger.EventCreated, ChangesStatus: true, At: f.now.Add(-20 * time.Minute)},
		ledger.EventRecord{ID: eventBase + 1, Item: id, Event: ledger.EventDispatched, ChangesStatus: true, At: f.now.Add(-15 * time.Minute)},
		ledger.EventRecord{ID: eventBase + 2, Item: id, Event: ledger.EventStarted, ChangesStatus: true, At: f.now.Add(-12 * time.Minute)},
		ledger.EventRecord{ID: eventBase + 3, Item: id, Event: ledger.EventSubmitted, Commit: baseCommit, ChangesStatus: true, At: f.now.Add(-10 * time.Minute)},
	)
	return ledger.RegisteredBranch{Item: id, Event: eventBase + 1, Branch: branch, Use: ledger.UseWork}
}

func checkNoOpenTransaction(t *testing.T, db *gorm.DB) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Errorf("opening connection pool: %v", err)
		return
	}
	if stats := pool.Stats(); stats.InUse != 0 {
		t.Errorf("NotReachable ran with %d database connections in use", stats.InUse)
	}
	ctx := context.Background()
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Errorf("taking connection to check for an open transaction: %v", err)
		return
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout = 200"); err != nil {
		t.Errorf("setting busy timeout: %v", err)
		return
	}
	defer func() { _, _ = conn.ExecContext(ctx, "PRAGMA busy_timeout = 5000") }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Errorf("NotReachable ran while a write transaction was open: %v", err)
		return
	}
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Errorf("releasing write lock: %v", err)
	}
}

func loadCheckAnomalies(t *testing.T, db *gorm.DB) []anomalyRow {
	t.Helper()
	var rows []anomalyRow
	if err := db.Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("load anomalies: %v", err)
	}
	return rows
}

func checkFlowPosition(t *testing.T, db *gorm.DB, project external.ProjectID) (positionRow, bool) {
	t.Helper()
	var rows []positionRow
	if err := db.Where("name = ? AND project_id = ?", positionNameFlow, project).Find(&rows).Error; err != nil {
		t.Fatalf("load position: %v", err)
	}
	if len(rows) == 0 {
		return positionRow{}, false
	}
	return rows[0], true
}

// TestCheckScheduledNormal checks a scheduled check applies its judgement, publishes notices and advances the flow position in one write transaction.
func TestCheckScheduledNormal(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Task ten", Status: ledger.EventDispatched, Owner: 101})
	f.led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Other task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putEvents(10, ledger.EventRecord{ID: 101, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putEvents(20, ledger.EventRecord{ID: 201, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putDeps(10, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true})
	f.led.putOwners(1, 101)
	unitBranch := f.addSubmittedUnit(11, 10, 102, 103, "feature/eleven", "base111", 110)
	f.led.putBranches(1, unitBranch)
	f.led.putChanges(ledger.Change{Seq: 7, Project: 1, Item: 10, Kind: ledger.ChangeEvent})

	facts := external.Facts{
		Issues:     []external.Issue{{Number: 7, Title: "Unrecorded issue", Open: true}},
		Branches:   []external.Branch{checkBranchPlace("feature/eleven", "tip222", now.Add(-5*time.Minute))},
		TargetHead: "targethead",
		ReadAt:     checkReadAt(now.Add(-time.Minute)),
	}
	f.ext.putFacts(1, facts)

	watch := anomalyRow{
		ProjectID: 1,
		Kind:      KindIssueUnrecorded,
		Key:       "issue/7",
		Since:     now.Add(-2 * time.Minute),
		Text:      "old note",
		Tell:      listTestTell(t, rules.RoleOwner),
		Basis:     listTestBasis(t, "reopened:-"),
	}
	if err := f.db.Create(&watch).Error; err != nil {
		t.Fatalf("insert watching anomaly: %v", err)
	}

	var reachFroms []string
	f.ext.putNotReachable(func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
		checkNoOpenTransaction(t, f.db)
		reachFroms = append(reachFroms, from)
		if !slices.Equal(commits, []string{"tip222"}) {
			t.Errorf("NotReachable from %s commits = %v, want [tip222]", from, commits)
		}
		return nil, nil
	})

	req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}

	if !slices.Equal(reachFroms, []string{"base111", "targethead"}) {
		t.Errorf("NotReachable calls from = %v, want [base111 targethead]", reachFroms)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
	}
	if rows[0].ID != watch.ID || rows[0].Kind != KindIssueUnrecorded || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(now) || rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(now) || rows[0].Since != watch.Since {
		t.Errorf("raised issue anomaly = %+v, want raised and notified at %v with since %v", rows[0], now, watch.Since)
	}
	if rows[1].Kind != KindDependencyNeverMet || rows[1].ItemID == nil || ledger.ItemID(*rows[1].ItemID) != 10 || rows[1].RaisedAt == nil || !rows[1].RaisedAt.Equal(now) || rows[1].NotifiedAt == nil || !rows[1].NotifiedAt.Equal(now) {
		t.Errorf("dependency anomaly = %+v, want raised and notified for item 10", rows[1])
	}

	pos, ok := checkFlowPosition(t, f.db, 1)
	if !ok || pos.Seq != 7 {
		t.Errorf("flow position = %+v (present=%v), want seq 7", pos, ok)
	}

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices = %d, want 2: %+v", len(notices), notices)
	}
	for i, row := range notices {
		if row.Event != notify.EventAnomaly {
			t.Errorf("notice %d event = %q, want %q", i, row.Event, notify.EventAnomaly)
		}
		if !row.At.Equal(now) {
			t.Errorf("notice %d at = %v, want %v", i, row.At, now)
		}
		if !slices.Equal(noticeRowRecipients(t, row), []session.SessionID{101}) {
			t.Errorf("notice %d recipients = %v, want [101]", i, noticeRowRecipients(t, row))
		}
	}
	issueNotice := notices[0]
	if issueNotice.ItemID != 0 || issueNotice.Text != fmt.Sprintf("%d  %s", watch.ID, rows[0].Text) {
		t.Errorf("issue notice item=%d text=%q", issueNotice.ItemID, issueNotice.Text)
	}
	if ids := noticeRowDataIDs(t, issueNotice); !slices.Equal(ids, []int64{int64(watch.ID)}) {
		t.Errorf("issue notice data ids = %v, want [%d]", ids, watch.ID)
	}
	depNotice := notices[1]
	if depNotice.ItemID != 10 || depNotice.Text != fmt.Sprintf("%d  %s", rows[1].ID, rows[1].Text) {
		t.Errorf("dependency notice item=%d text=%q", depNotice.ItemID, depNotice.Text)
	}
	if ids := noticeRowDataIDs(t, depNotice); !slices.Equal(ids, []int64{int64(rows[1].ID)}) {
		t.Errorf("dependency notice data ids = %v, want [%d]", ids, rows[1].ID)
	}
}

// TestCheckMergesUnrecordedIssues checks many unrecorded issues become one merged notice while the list keeps each anomaly.
func TestCheckMergesUnrecordedIssues(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 10 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putOwners(1, 201)
	issues := make([]external.Issue, 0, 37)
	for i := 1; i <= 37; i++ {
		issues = append(issues, external.Issue{Number: i, Title: fmt.Sprintf("issue %d", i), Open: true})
	}
	f.ext.putFacts(1, external.Facts{Issues: issues, ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.ext.putNotReachable(func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
		t.Fatalf("NotReachable called without any commit checks")
		return nil, nil
	})

	req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("first check: %v", err)
	}
	if got := len(loadStandInNotices(t, f.db)); got != 0 {
		t.Fatalf("notices after first check = %d, want 0", got)
	}
	if got := f.notifier.callCount(); got != 0 {
		t.Fatalf("Publish calls after first check = %d, want 0", got)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 37 {
		t.Fatalf("watching anomalies = %d, want 37", len(rows))
	}
	for _, row := range rows {
		if row.RaisedAt != nil || row.NotifiedAt != nil || row.Kind != KindIssueUnrecorded {
			t.Errorf("watching row = %+v, want unraised issue-unrecorded", row)
		}
	}

	secondNow := now.Add(11 * time.Minute)
	req.Now = secondNow
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("second check: %v", err)
	}

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
	}
	notice := notices[0]
	if notice.ItemID != 0 {
		t.Errorf("notice item = %d, want 0", notice.ItemID)
	}
	if !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{201}) {
		t.Errorf("notice recipients = %v, want [201]", noticeRowRecipients(t, notice))
	}
	if !notice.At.Equal(secondNow) || notice.Event != notify.EventAnomaly {
		t.Errorf("notice at=%v event=%q, want %v and %q", notice.At, notice.Event, secondNow, notify.EventAnomaly)
	}
	lines := strings.Split(notice.Text, "\n")
	if len(lines) != 37 {
		t.Fatalf("notice has %d lines, want 37", len(lines))
	}
	ids := noticeRowDataIDs(t, notice)
	if len(ids) != 37 {
		t.Fatalf("notice data has %d ids, want 37", len(ids))
	}
	for i, row := range rows {
		wantLine := fmt.Sprintf("%d  %s", row.ID, row.Text)
		if lines[i] != wantLine {
			t.Errorf("notice line %d = %q, want %q", i, lines[i], wantLine)
		}
		if ids[i] != int64(row.ID) {
			t.Errorf("notice data id %d = %d, want %d", i, ids[i], row.ID)
		}
	}
	current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(current) != 37 {
		t.Errorf("current anomalies = %d, want 37", len(current))
	}
}

// TestCheckNoticeRecipientsAndItems checks notices group recipients, name the shared item only when all anomalies share one, and keep item-less anomalies separate.
func TestCheckNoticeRecipientsAndItems(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	addDependency := func(id ledger.ItemID, owner session.SessionID, ons ...ledger.ItemID) {
		f.led.putItem(ledger.Item{ID: id, Project: 1, Kind: ledger.KindUnit, Title: fmt.Sprintf("unit %d", id), Status: ledger.EventCreated, Owner: owner})
		f.led.putEvents(id, ledger.EventRecord{ID: ledger.EventID(id), Item: id, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)})
		deps := make([]ledger.Dependency, 0, len(ons))
		for _, on := range ons {
			deps = append(deps, ledger.Dependency{On: on, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true})
		}
		f.led.putDeps(id, deps...)
	}
	addTarget := func(id ledger.ItemID) {
		f.led.putItem(ledger.Item{ID: id, Project: 1, Kind: ledger.KindTask, Title: fmt.Sprintf("target %d", id), Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
		f.led.putEvents(id, ledger.EventRecord{ID: ledger.EventID(1000 + id), Item: id, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-time.Hour)})
	}
	for id := ledger.ItemID(20); id <= 26; id++ {
		addTarget(id)
	}
	addDependency(10, 1, 20)
	addDependency(11, 2, 21)
	addDependency(12, 1, 22, 23)
	addDependency(13, 1, 24)
	addDependency(14, 3, 25, 26)
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.ext.putNotReachable(func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
		t.Fatalf("NotReachable called without any commit checks")
		return nil, nil
	})

	req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}

	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 7 {
		t.Fatalf("anomalies = %d, want 7: %+v", len(rows), rows)
	}
	rowByID := make(map[AnomalyID]anomalyRow, len(rows))
	for _, row := range rows {
		rowByID[row.ID] = row
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 3 {
		t.Fatalf("notices = %d, want 3: %+v", len(notices), notices)
	}
	byRecipients := make(map[string]standInNoticeRow, len(notices))
	for _, notice := range notices {
		byRecipients[fmt.Sprint(noticeRowRecipients(t, notice))] = notice
	}
	ownerOne, ok := byRecipients["[1]"]
	if !ok {
		t.Fatalf("no notice for recipients [1]; got %+v", notices)
	}
	if ownerOne.ItemID != 0 {
		t.Errorf("notice for recipients [1] item = %d, want 0 for different items", ownerOne.ItemID)
	}
	assertNoticeLines := func(notice standInNoticeRow, wantItems int) []int64 {
		t.Helper()
		lines := strings.Split(notice.Text, "\n")
		ids := noticeRowDataIDs(t, notice)
		if len(lines) != wantItems || len(ids) != wantItems {
			t.Fatalf("notice item=%d has %d lines and %d data ids, want %d", notice.ItemID, len(lines), len(ids), wantItems)
		}
		for i, line := range lines {
			row, found := rowByID[AnomalyID(ids[i])]
			if !found {
				t.Errorf("notice data id %d has no anomaly row", ids[i])
				continue
			}
			if want := fmt.Sprintf("%d  %s", row.ID, row.Text); line != want {
				t.Errorf("notice line %d = %q, want %q", i, line, want)
			}
		}
		return ids
	}
	idsOne := assertNoticeLines(ownerOne, 4)
	wantOwnerOne := make(map[int64]bool)
	for _, row := range rows {
		if row.ItemID != nil && (*row.ItemID == 10 || *row.ItemID == 12 || *row.ItemID == 13) {
			wantOwnerOne[int64(row.ID)] = true
		}
	}
	for _, id := range idsOne {
		if !wantOwnerOne[id] {
			t.Errorf("notice for recipients [1] includes unexpected anomaly %d", id)
		}
		delete(wantOwnerOne, id)
	}
	if len(wantOwnerOne) != 0 {
		t.Errorf("notice for recipients [1] misses anomalies %v", wantOwnerOne)
	}

	ownerTwo, ok := byRecipients["[2]"]
	if !ok {
		t.Fatalf("no notice for recipients [2]; got %+v", notices)
	}
	if ownerTwo.ItemID != 11 {
		t.Errorf("notice for recipients [2] item = %d, want 11", ownerTwo.ItemID)
	}
	assertNoticeLines(ownerTwo, 1)

	ownerThree, ok := byRecipients["[3]"]
	if !ok {
		t.Fatalf("no notice for recipients [3]; got %+v", notices)
	}
	if ownerThree.ItemID != 14 {
		t.Errorf("notice for recipients [3] item = %d, want 14", ownerThree.ItemID)
	}
	assertNoticeLines(ownerThree, 2)
}

// TestCheckEmptyRecipientsNotifiedLater checks anomalies without recipients stay unnotified until an owner exists on a later check.
func TestCheckEmptyRecipientsNotifiedLater(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: now.Add(-5 * time.Minute), Detail: "cannot read"})

	req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("first check: %v", err)
	}
	if got := len(loadStandInNotices(t, f.db)); got != 0 {
		t.Fatalf("notices without owners = %d, want 0", got)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies without owners = %d, want 1: %+v", len(rows), rows)
	}
	if rows[0].Kind != KindExternalUnreadable || rows[0].RaisedAt == nil || rows[0].NotifiedAt != nil {
		t.Errorf("anomaly = %+v, want raised external-unreadable without notified_at", rows[0])
	}

	f.led.putOwners(1, 55)
	later := now.Add(time.Minute)
	req.Now = later
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("second check: %v", err)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices after owner exists = %d, want 1: %+v", len(notices), notices)
	}
	notice := notices[0]
	if notice.ItemID != 0 || notice.Event != notify.EventAnomaly || !notice.At.Equal(later) {
		t.Errorf("notice item=%d event=%q at=%v", notice.ItemID, notice.Event, notice.At)
	}
	if !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{55}) {
		t.Errorf("notice recipients = %v, want [55]", noticeRowRecipients(t, notice))
	}
	if ids := noticeRowDataIDs(t, notice); !slices.Equal(ids, []int64{int64(rows[0].ID)}) {
		t.Errorf("notice data ids = %v, want [%d]", ids, rows[0].ID)
	}
	after := loadCheckAnomalies(t, f.db)
	if len(after) != 1 || after[0].ID != rows[0].ID || after[0].NotifiedAt == nil || !after[0].NotifiedAt.Equal(later) || after[0].RaisedAt == nil || !after[0].RaisedAt.Equal(now) {
		t.Errorf("anomaly after second check = %+v, want original raised at %v and notified at %v", after, now, later)
	}
}

// TestCheckScheduledRulesInvalid checks invalid rules raise rules-invalid while still checking external mismatches without rules.
func TestCheckScheduledRulesInvalid(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putOwners(1, 7)
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})

	problem := "example rules file: line 1 is missing a field"
	req := checkRequest{Project: 1, Now: now, Rules: nil, RulesProblem: problem}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies = %d, want 1: %+v", len(rows), rows)
	}
	if rows[0].Kind != KindRulesInvalid || rows[0].Key != "file" || rows[0].Text != problem {
		t.Errorf("rules-invalid anomaly = %+v, want kind rules-invalid key file text %q", rows[0], problem)
	}
	if rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(now) || rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(now) {
		t.Errorf("rules-invalid anomaly = %+v, want raised and notified at %v", rows[0], now)
	}
	if pos, ok := checkFlowPosition(t, f.db, 1); ok {
		t.Errorf("flow position advanced with empty rules: %+v", pos)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
	}
	if notices[0].ItemID != 0 || !slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{7}) {
		t.Errorf("notice item=%d recipients=%v, want 0 and [7]", notices[0].ItemID, noticeRowRecipients(t, notices[0]))
	}
	if want := fmt.Sprintf("%d  %s", rows[0].ID, problem); notices[0].Text != want {
		t.Errorf("notice text = %q, want %q", notices[0].Text, want)
	}
}

// TestCheckNotReachableFailureFreezesOnlyAffected checks a failed reachability query freezes only the anomaly that depends on it.
func TestCheckNotReachableFailureFreezesOnlyAffected(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 0})
	f.addProject(1, "example/app")
	registerA := f.addSubmittedUnit(10, 0, 1, 2, "feature/a", "base-a", 100)
	registerB := f.addSubmittedUnit(20, 0, 1, 2, "feature/b", "base-b", 200)
	f.led.putBranches(1, registerA, registerB)
	f.ext.putFacts(1, external.Facts{
		Branches: []external.Branch{
			checkBranchPlace("feature/a", "tip-a", now.Add(-5*time.Minute)),
			checkBranchPlace("feature/b", "tip-b", now.Add(-5*time.Minute)),
		},
		TargetHead: "target-a",
		ReadAt:     checkReadAt(now.Add(-time.Minute)),
	})

	raisedAt := now.Add(-20 * time.Minute)
	notifiedAt := now.Add(-19 * time.Minute)
	existing := anomalyRow{
		ProjectID:  1,
		Kind:       KindCommitsAfterSubmit,
		Key:        "item/10",
		ItemID:     itemIDPointer(10),
		Since:      now.Add(-30 * time.Minute),
		Text:       "Unit 10 has new commits after submission",
		Tell:       listTestTell(t, rules.RoleOwner, rules.RoleAssignee),
		Basis:      listTestBasis(t, "event:103", "tip-a"),
		RaisedAt:   &raisedAt,
		NotifiedAt: &notifiedAt,
	}
	if err := f.db.Create(&existing).Error; err != nil {
		t.Fatalf("insert existing anomaly: %v", err)
	}

	var logBuf bytes.Buffer
	ctx := speedlog.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&logBuf, nil)))
	var called []string
	f.ext.putNotReachable(func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
		called = append(called, from)
		switch from {
		case "base-a":
			return nil, errors.New("git rev-list failed")
		case "base-b":
			return []string{"tip-b"}, nil
		case "target-a":
			return []string{"tip-a", "tip-b"}, nil
		default:
			t.Errorf("unexpected NotReachable from %q", from)
			return nil, nil
		}
	})

	req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
	if err := f.svc.check(ctx, req); err != nil {
		t.Fatalf("check: %v", err)
	}
	if !slices.Equal(called, []string{"base-a", "base-b", "target-a"}) {
		t.Errorf("NotReachable froms = %v, want [base-a base-b target-a]", called)
	}
	if !strings.Contains(logBuf.String(), "rev-list failed") {
		t.Errorf("log = %q, want the reachability error", logBuf.String())
	}

	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
	}
	byKey := make(map[string]anomalyRow, len(rows))
	for _, row := range rows {
		byKey[string(row.Kind)+"|"+row.Key] = row
	}
	kept, ok := byKey[string(KindCommitsAfterSubmit)+"|item/10"]
	if !ok {
		t.Fatal("existing anomaly for unit 10 disappeared")
	}
	if kept.ID != existing.ID || kept.ClearedAt != nil || kept.Text != existing.Text {
		t.Errorf("frozen row changed: %+v", kept)
	}
	created, ok := byKey[string(KindCommitsAfterSubmit)+"|item/20"]
	if !ok {
		t.Fatal("unit 20 anomaly was not created")
	}
	if created.RaisedAt == nil || created.NotifiedAt == nil || !created.RaisedAt.Equal(now) || !created.NotifiedAt.Equal(now) {
		t.Errorf("unit 20 anomaly = %+v, want raised and notified at %v", created, now)
	}
	if created.ID == existing.ID {
		t.Errorf("unit 20 reused the frozen anomaly ID")
	}

	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
	}
	if notices[0].ItemID != 20 {
		t.Errorf("notice item = %d, want 20", notices[0].ItemID)
	}
	if ids := noticeRowDataIDs(t, notices[0]); !slices.Equal(ids, []int64{int64(created.ID)}) {
		t.Errorf("notice data ids = %v, want [%d]", ids, created.ID)
	}
}

// TestCheckRulesEmptyKeepsPositionAndCatchesUp checks a check without rules leaves the flow position unchanged and a later valid check catches up flow anomalies.
func TestCheckRulesEmptyKeepsPositionAndCatchesUp(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindUnit, Title: "In-progress unit", Status: ledger.EventStarted, Owner: 1})
	f.led.putEvents(10,
		ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)},
		ledger.EventRecord{ID: 2, Item: 10, Event: ledger.EventStarted, ChangesStatus: true, At: now.Add(-30 * time.Minute)},
	)
	f.led.putItem(ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "Ended unit", Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1})
	f.led.putEvents(11,
		ledger.EventRecord{ID: 10, Item: 11, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-2 * time.Hour)},
		ledger.EventRecord{ID: 11, Item: 11, Event: ledger.EventStarted, ChangesStatus: true, At: now.Add(-90 * time.Minute)},
		ledger.EventRecord{ID: 12, Item: 11, Event: ledger.EventLanded, ChangesStatus: true, At: now.Add(-time.Hour)},
	)
	f.led.putChanges(
		ledger.Change{Seq: 4, Project: 1, Item: 10, Kind: ledger.ChangeEvent},
		ledger.Change{Seq: 5, Project: 1, Item: 11, Kind: ledger.ChangeEvent},
	)
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})

	req := checkRequest{Project: 1, Now: now}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check with empty rules: %v", err)
	}
	if pos, ok := checkFlowPosition(t, f.db, 1); ok {
		t.Errorf("flow position advanced with empty rules: %+v", pos)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies with empty rules = %+v, want none", rows)
	}

	later := now.Add(time.Minute)
	req.Now = later
	req.Rules = checkOrderRules(t)
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check with rules restored: %v", err)
	}

	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies after rules restored = %d, want 2: %+v", len(rows), rows)
	}
	byKey := make(map[string]anomalyRow, len(rows))
	for _, row := range rows {
		byKey[string(row.Kind)+"|"+row.Key] = row
	}
	for _, key := range []string{"event/2", "event/11"} {
		row, ok := byKey[string(KindPreviousMismatch)+"|"+key]
		if !ok {
			t.Errorf("missing previous-mismatch anomaly %s; got %v", key, rows)
			continue
		}
		if row.RaisedAt == nil || !row.RaisedAt.Equal(later) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(later) {
			t.Errorf("anomaly %s raised_at=%v notified_at=%v, want %v", key, row.RaisedAt, row.NotifiedAt, later)
		}
	}
	pos, ok := checkFlowPosition(t, f.db, 1)
	if !ok || pos.Seq != 5 {
		t.Errorf("flow position after rules restored = %+v (present=%v), want seq 5", pos, ok)
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 1 {
		t.Fatalf("notices after rules restored = %d, want 1: %+v", len(notices), notices)
	}
	if notices[0].ItemID != 0 || len(strings.Split(notices[0].Text, "\n")) != 2 {
		t.Errorf("restored notice item=%d text=%q, want item 0 with 2 lines", notices[0].ItemID, notices[0].Text)
	}
}

// TestCheckDismissedDuringReachNotRaisedAgain checks an anomaly dismissed while reachability runs is not raised again by that same check.
func TestCheckDismissedDuringReachNotRaisedAgain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		dismissLag time.Duration
	}{
		{name: "dismissed at check time", dismissLag: 0},
		{name: "dismissed after check time", dismissLag: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			now := checkBase
			f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
			f.addProject(1, "example/app")
			f.led.addDecisionFn = func(tx *gorm.DB, d ledger.Decision) (ledger.DecisionID, error) {
				return 1, nil
			}
			f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Waiting task", Status: ledger.EventCreated, Owner: 1})
			f.led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Other task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
			f.led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)})
			f.led.putEvents(20, ledger.EventRecord{ID: 2, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-time.Hour)})
			dep := ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true}
			f.led.putDeps(10, dep)
			register := f.addSubmittedUnit(11, 10, 1, 2, "feature/reach", "base-reach", 300)
			f.led.putBranches(1, register)
			f.ext.putFacts(1, external.Facts{
				Branches:   []external.Branch{checkBranchPlace("feature/reach", "tip-reach", now.Add(-5*time.Minute))},
				TargetHead: "head-reach",
				ReadAt:     checkReadAt(now.Add(-time.Minute)),
			})

			raisedAt := now.Add(-5 * time.Minute)
			notifiedAt := now.Add(-4 * time.Minute)
			row := anomalyRow{
				ProjectID:  1,
				Kind:       KindDependencyNeverMet,
				Key:        flowDependencyKey(10, dep),
				ItemID:     itemIDPointer(10),
				Since:      now.Add(-10 * time.Minute),
				Text:       "old note",
				Tell:       listTestTell(t, rules.RoleOwner),
				Basis:      listTestBasis(t, "old-basis"),
				RaisedAt:   &raisedAt,
				NotifiedAt: &notifiedAt,
			}
			if err := f.db.Create(&row).Error; err != nil {
				t.Fatalf("insert anomaly: %v", err)
			}

			dismissAt := now.Add(tc.dismissLag)
			var dismissErr error
			dismissed := false
			f.ext.putNotReachable(func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
				if dismissed {
					return nil, nil
				}
				dismissed = true
				dismissErr = dbtx.Write(ctx, f.db, func(tx *gorm.DB) error {
					_, _, err := f.svc.dismiss(tx, session.SessionID(77), []AnomalyID{row.ID}, "already known", dismissAt)
					return err
				})
				return nil, nil
			})

			req := checkRequest{Project: 1, Now: now}
			if err := f.svc.check(t.Context(), req); err != nil {
				t.Fatalf("check: %v", err)
			}
			if dismissErr != nil {
				t.Fatalf("dismiss during reach: %v", dismissErr)
			}
			if !dismissed {
				t.Fatal("NotReachable was not called, dismiss did not run")
			}
			rows := loadCheckAnomalies(t, f.db)
			if len(rows) != 1 {
				t.Fatalf("anomalies = %d, want only the dismissed row: %+v", len(rows), rows)
			}
			got := rows[0]
			if got.ID != row.ID || got.DismissedAt == nil || !got.DismissedAt.Equal(dismissAt) {
				t.Errorf("row = %+v, want ID %d dismissed at %v", got, row.ID, dismissAt)
			}
			if got.ClearedAt != nil || got.Text != row.Text || got.RaisedAt == nil || !got.RaisedAt.Equal(raisedAt) {
				t.Errorf("dismissed row changed beyond dismissal: %+v", got)
			}
			if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
				t.Errorf("notices = %+v, want none for dismissal during check", notices)
			}
		})
	}
}

// TestCheckFailEachWrite checks every write statement in a check is atomic so a failed check leaves the list, notices and position unchanged.
func TestCheckFailEachWrite(t *testing.T) {
	t.Parallel()

	now := checkBase
	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-check-write-fault",
		Resources: []any{fault.Plugin()},
	}
	db := dbtest.Open(t, Module(Options{}), standInNoticeTableModule(t), faultModule)
	f := newCheckFixtureOnDB(t, db, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Waiting task", Status: ledger.EventCreated, Owner: 1})
	f.led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Other task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putEvents(20, ledger.EventRecord{ID: 2, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putDeps(10, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true})
	f.led.putOwners(1, 1)
	f.led.putChanges(ledger.Change{Seq: 9, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	f.ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: now.Add(-5 * time.Minute), Detail: "cannot read"})

	req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
	dbtest.FailEachWrite(t, f.db, fault, func() error {
		return f.svc.check(t.Context(), req)
	})

	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies after FailEachWrite = %d, want 2: %+v", len(rows), rows)
	}
	for _, row := range rows {
		if row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) {
			t.Errorf("anomaly after FailEachWrite = %+v, want raised and notified at %v", row, now)
		}
	}
	notices := loadStandInNotices(t, f.db)
	if len(notices) != 2 {
		t.Fatalf("notices after FailEachWrite = %d, want 2: %+v", len(notices), notices)
	}
	pos, ok := checkFlowPosition(t, f.db, 1)
	if !ok || pos.Seq != 9 {
		t.Errorf("flow position after FailEachWrite = %+v (present=%v), want seq 9", pos, ok)
	}

	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("repeat check: %v", err)
	}
	if again := loadStandInNotices(t, f.db); len(again) != len(notices) || again[0].ID != notices[0].ID || again[1].ID != notices[1].ID {
		t.Errorf("notices after repeat = %+v, want the same two notices %+v", again, notices)
	}
	if again := loadCheckAnomalies(t, f.db); len(again) != 2 || again[0].ID != rows[0].ID || again[1].ID != rows[1].ID {
		t.Errorf("anomalies after repeat = %+v, want the same two anomalies %+v", again, rows)
	}
}

// TestCheckPublishErrorRollsBack checks a notice publish error rolls back the whole apply transaction.
func TestCheckPublishErrorRollsBack(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Waiting task", Status: ledger.EventCreated, Owner: 1})
	f.led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Other task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putEvents(20, ledger.EventRecord{ID: 2, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putDeps(10, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true})
	f.led.putChanges(ledger.Change{Seq: 6, Project: 1, Item: 10, Kind: ledger.ChangeEvent})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	publishErr := errors.New("notify unavailable")
	f.notifier.setHook(func(tx *gorm.DB, n notify.Notice) error {
		return publishErr
	})

	err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)})
	if !errors.Is(err, publishErr) {
		t.Fatalf("check error = %v, want %v", err, publishErr)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Errorf("anomalies after publish failure = %+v, want none", rows)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Errorf("notices after publish failure = %+v, want none", notices)
	}
	if pos, ok := checkFlowPosition(t, f.db, 1); ok {
		t.Errorf("flow position after publish failure = %+v, want absent", pos)
	}
}

// TestCheckImmediateNotCompleted checks an immediate check for a task no longer completed returns without judging or writing anomalies.
func TestCheckImmediateNotCompleted(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Task", Status: ledger.EventStarted, Owner: 1})
	f.led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})

	req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t), Task: 10}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Errorf("anomalies for unfinished task = %+v, want none", rows)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
		t.Errorf("notices for unfinished task = %+v, want none", notices)
	}
	if pos, ok := checkFlowPosition(t, f.db, 1); ok {
		t.Errorf("flow position for unfinished task = %+v, want absent", pos)
	}
	for _, call := range f.ext.calls {
		if call.Method == "Facts" {
			t.Errorf("gather ran for unfinished task")
		}
	}
}

// TestCheckImmediateScope checks an immediate check affects only the completed task and its units and leaves the flow position unchanged.
func TestCheckImmediateScope(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putOwners(1, 1)
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Completed task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1})
	f.led.putItem(ledger.Item{ID: 11, Parent: 10, Project: 1, Kind: ledger.KindUnit, Title: "Ended unit", Issue: 41, Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1, Assignee: 2})
	f.led.putEvents(11,
		ledger.EventRecord{ID: 1, Item: 11, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-3 * time.Hour)},
		ledger.EventRecord{ID: 2, Item: 11, Event: ledger.EventStarted, ChangesStatus: true, At: now.Add(-2 * time.Hour)},
		ledger.EventRecord{ID: 3, Item: 11, Event: ledger.EventLanded, ChangesStatus: true, At: now.Add(-time.Hour)},
	)
	f.led.putItem(ledger.Item{ID: 14, Parent: 10, Project: 1, Kind: ledger.KindUnit, Title: "Unfinished unit", Status: ledger.EventCreated, Owner: 1})
	f.led.putItem(ledger.Item{ID: 15, Parent: 14, Project: 1, Kind: ledger.KindWorkItem, Title: "Work item", Status: ledger.EventCreated, Owner: 1})
	f.led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Other task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putEvents(20, ledger.EventRecord{ID: 20, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putDeps(15, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true})
	f.led.putItem(ledger.Item{ID: 13, Project: 1, Kind: ledger.KindUnit, Title: "Unrelated unit", Status: ledger.EventCreated, Owner: 1})
	f.led.putDeps(13, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true})
	f.ext.putFacts(1, external.Facts{
		Issues: []external.Issue{{Number: 41, Title: "Still-open issue", Open: true}},
		ReadAt: checkReadAt(now.Add(-time.Minute)),
	})
	f.ext.putNotReachable(func(ctx context.Context, id external.ProjectID, from string, commits []string) ([]string, error) {
		t.Fatalf("NotReachable called without any commit checks")
		return nil, nil
	})

	req := checkRequest{Project: 1, Now: now, Rules: checkOrderRules(t), Task: 10}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}

	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("anomalies = %d, want 2 for task's unit: %+v", len(rows), rows)
	}
	kinds := make(map[Kind]bool, len(rows))
	for _, row := range rows {
		if row.ItemID == nil || ledger.ItemID(*row.ItemID) != 11 {
			t.Errorf("anomaly outside scope was raised: %+v", row)
		}
		if row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.NotifiedAt == nil {
			t.Errorf("immediate anomaly not raised and notified: %+v", row)
		}
		kinds[row.Kind] = true
	}
	if !kinds[KindIssueLeftOpen] || !kinds[KindPreviousMismatch] {
		t.Errorf("anomaly kinds = %v, want issue-left-open and previous-mismatch", kinds)
	}
	if pos, ok := checkFlowPosition(t, f.db, 1); ok {
		t.Errorf("immediate check advanced flow position: %+v", pos)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 2 {
		t.Errorf("notices = %d, want 2 (assignee for issue, owner for order): %+v", len(notices), notices)
	}
}

// TestCheckImmediateRulesEmpty checks an immediate check without valid rules still raises external anomalies and leaves the flow position unchanged.
func TestCheckImmediateRulesEmpty(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Completed task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1})
	f.led.putItem(ledger.Item{ID: 11, Parent: 10, Project: 1, Kind: ledger.KindUnit, Title: "Unfinished unit", Status: ledger.EventStarted, Owner: 1})
	f.led.putEvents(11,
		ledger.EventRecord{ID: 1, Item: 11, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-2 * time.Hour)},
		ledger.EventRecord{ID: 2, Item: 11, Event: ledger.EventStarted, ChangesStatus: true, At: now.Add(-time.Hour)},
	)
	f.led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Other task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putEvents(20, ledger.EventRecord{ID: 20, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putDeps(11, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true})
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})

	req := checkRequest{Project: 1, Now: now, Rules: nil, RulesProblem: "invalid rules file", Task: 10}
	if err := f.svc.check(t.Context(), req); err != nil {
		t.Fatalf("check: %v", err)
	}
	rows := loadCheckAnomalies(t, f.db)
	if len(rows) != 1 {
		t.Fatalf("anomalies with empty rules = %d, want 1: %+v", len(rows), rows)
	}
	if rows[0].Kind != KindDependencyNeverMet {
		t.Errorf("anomaly kind = %q, want %q; rule-based kinds must stay frozen", rows[0].Kind, KindDependencyNeverMet)
	}
	if pos, ok := checkFlowPosition(t, f.db, 1); ok {
		t.Errorf("immediate check with empty rules wrote position: %+v", pos)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
		t.Errorf("notices = %d, want 1: %+v", len(notices), notices)
	}
}

// TestCheckImmediateNotBefore checks an immediate check keeps only sources read at or after its wait boundary.
func TestCheckImmediateNotBefore(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		notBefore   time.Time
		wantAnomaly bool
	}{
		{
			name:        "source read before not-before excluded",
			notBefore:   checkBase.Add(-5 * time.Minute),
			wantAnomaly: false,
		},
		{
			name:        "source read at not-before kept",
			notBefore:   checkBase.Add(-10 * time.Minute),
			wantAnomaly: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			now := checkBase
			f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
			f.addProject(1, "example/app")
			f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Completed task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1})
			f.led.putItem(ledger.Item{ID: 11, Parent: 10, Project: 1, Kind: ledger.KindUnit, Title: "Ended unit", Issue: 41, Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 1, Assignee: 2})
			f.led.putEvents(11,
				ledger.EventRecord{ID: 1, Item: 11, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-3 * time.Hour)},
				ledger.EventRecord{ID: 2, Item: 11, Event: ledger.EventStarted, ChangesStatus: true, At: now.Add(-2 * time.Hour)},
				ledger.EventRecord{ID: 3, Item: 11, Event: ledger.EventLanded, ChangesStatus: true, At: now.Add(-time.Hour)},
			)
			f.ext.putFacts(1, external.Facts{
				Issues: []external.Issue{{Number: 41, Title: "Still-open issue", Open: true}},
				ReadAt: checkReadAt(now.Add(-10 * time.Minute)),
			})

			req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t), Task: 10, NotBefore: tc.notBefore}
			if err := f.svc.check(t.Context(), req); err != nil {
				t.Fatalf("check: %v", err)
			}
			rows := loadCheckAnomalies(t, f.db)
			if tc.wantAnomaly {
				if len(rows) != 1 || rows[0].Kind != KindIssueLeftOpen || rows[0].ItemID == nil || ledger.ItemID(*rows[0].ItemID) != 11 {
					t.Fatalf("anomalies = %+v, want issue-left-open for unit 11", rows)
				}
				if notices := loadStandInNotices(t, f.db); len(notices) != 1 {
					t.Errorf("notices = %d, want 1", len(notices))
				}
			} else {
				if len(rows) != 0 {
					t.Errorf("anomalies = %+v, want none for source read before not-before", rows)
				}
				if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
					t.Errorf("notices = %+v, want none", notices)
				}
			}
		})
	}
}

// TestCheckRereadsInputsBeforeJudging checks a change made during the reachability query is seen by the judging read, not the first one.
func TestCheckRereadsInputsBeforeJudging(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
	f.addProject(1, "example/app")
	f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Waiting task", Status: ledger.EventCreated, Owner: 1})
	f.led.putItem(ledger.Item{ID: 20, Project: 1, Kind: ledger.KindTask, Title: "Other task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
	f.led.putEvents(10, ledger.EventRecord{ID: 1, Item: 10, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putEvents(20, ledger.EventRecord{ID: 2, Item: 20, Event: ledger.EventCompleted, ChangesStatus: true, At: now.Add(-time.Hour)})
	f.led.putDeps(10, ledger.Dependency{On: 20, Until: ledger.EventCompleted, Blocks: ledger.StepStart, NeverMet: true})
	register := f.addSubmittedUnit(11, 10, 1, 2, "feature/reach", "base-reach", 300)
	f.led.putBranches(1, register)
	f.ext.putFacts(1, external.Facts{
		Branches:   []external.Branch{checkBranchPlace("feature/reach", "tip-reach", now.Add(-5*time.Minute))},
		TargetHead: "head-reach",
		ReadAt:     checkReadAt(now.Add(-time.Minute)),
	})
	var cleared bool
	f.ext.putNotReachable(func(_ context.Context, _ external.ProjectID, _ string, _ []string) ([]string, error) {
		if !cleared {
			cleared = true
			f.led.putDeps(10)
		}
		return nil, nil
	})

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
		t.Fatalf("check: %v", err)
	}
	if !cleared {
		t.Fatal("NotReachable was not called, the dependency was not cleared")
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
		t.Fatalf("anomalies = %+v, want none after the dependency was cleared during reach", rows)
	}
}

// TestCheckUnitOfOncePerTargetCommit checks a check queries target commit unit attribution once per distinct commit and skips it in the reach read.
func TestCheckUnitOfOncePerTargetCommit(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: time.Minute})
	f.addProject(1, "example/app")
	f.ext.putTargetCommits(1,
		external.TargetCommit{Commit: "c1", SeenAt: now.Add(-time.Hour)},
		external.TargetCommit{Commit: "c2", SeenAt: now.Add(-time.Hour)},
		external.TargetCommit{Commit: "c1", SeenAt: now.Add(-time.Hour)},
	)
	f.led.putUnitOf(1, "c1", 10)
	f.led.putUnitOf(1, "c2", 10)
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
		t.Fatalf("check: %v", err)
	}
	unitCalls := gatherCallsByMethod(f.led.calls, "UnitOf")
	if len(unitCalls) != 2 {
		t.Fatalf("UnitOf calls = %+v, want one per distinct target commit", unitCalls)
	}
	commits := []string{unitCalls[0].Commit, unitCalls[1].Commit}
	slices.Sort(commits)
	if !slices.Equal(commits, []string{"c1", "c2"}) {
		t.Errorf("UnitOf commits = %v, want [c1 c2] once each", commits)
	}
	targetCalls := 0
	for _, call := range f.ext.calls {
		if call.Method == "TargetCommits" {
			targetCalls++
		}
	}
	if targetCalls != 1 {
		t.Errorf("TargetCommits calls = %d, want 1 in the judging read", targetCalls)
	}
}
