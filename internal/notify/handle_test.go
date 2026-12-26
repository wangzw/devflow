package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type handleFixture struct {
	db    *gorm.DB
	clock *testclock.Clock
	ext   *fakeExternal
	led   *fakeLedger
	sess  *fakeSession
	mod   *module
	h     handler
}

func newHandleFixture(t *testing.T) *handleFixture {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour})
	db := assembly.DB
	f := &handleFixture{db: db, clock: clk, ext: &fakeExternal{}, led: &fakeLedger{}, sess: &fakeSession{}}
	f.mod = &module{
		clock:            clk,
		retention:        time.Hour,
		db:               db,
		external:         f.ext,
		ledger:           f.led,
		session:          f.sess,
		changelogLog:     assembly.Log,
		changelogStarter: assembly.Starter,
	}
	f.h = newHandler(f.mod)
	return f
}

func (f *handleFixture) runLedger(t *testing.T, c ledger.Change) error {
	t.Helper()
	return f.runLedgerMeta(t, c, storedMetadata{})
}

func (f *handleFixture) runLedgerMeta(t *testing.T, c ledger.Change, meta storedMetadata) error {
	t.Helper()
	f.led.resetHandles()
	f.ext.resetHandles()
	return dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		setStoredMetadata(tx, meta)
		handleErr := f.h.ledgerChange(tx, c)
		f.requireHandlesInTx(t, tx)
		return handleErr
	})
}

func (f *handleFixture) runExternal(t *testing.T, c external.Change) error {
	t.Helper()
	return f.runExternalMeta(t, c, storedMetadata{})
}

func (f *handleFixture) runExternalMeta(t *testing.T, c external.Change, meta storedMetadata) error {
	t.Helper()
	f.led.resetHandles()
	f.ext.resetHandles()
	return dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		setStoredMetadata(tx, meta)
		handleErr := f.h.externalChange(tx, c)
		f.requireHandlesInTx(t, tx)
		return handleErr
	})
}

func (f *handleFixture) requireHandlesInTx(t *testing.T, tx *gorm.DB) {
	t.Helper()
	for _, call := range f.led.handlesSnapshot() {
		requireCallerTransaction(t, "ledger."+call.method, call.handle, tx)
	}
	for _, call := range f.ext.handlesSnapshot() {
		requireCallerTransaction(t, "external."+call.method, call.handle, tx)
	}
}

func requireCallerTransaction(t *testing.T, what string, got, tx *gorm.DB) {
	t.Helper()
	if got == nil || got.Statement == nil || got.Statement.ConnPool == nil {
		t.Errorf("%s received a non-transaction handle", what)
		return
	}
	if tx == nil || tx.Statement == nil || tx.Statement.ConnPool == nil {
		t.Fatal("caller passed no transaction")
	}
	if got.Statement.ConnPool != tx.Statement.ConnPool {
		t.Errorf("%s received a handle outside the caller's transaction", what)
	}
}

func (f *handleFixture) mustLedger(t *testing.T, what string, c ledger.Change) {
	t.Helper()
	if err := f.runLedger(t, c); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (f *handleFixture) mustExternal(t *testing.T, what string, c external.Change) {
	t.Helper()
	if err := f.runExternal(t, c); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

type handleNoticeRow struct {
	Number    int64     `gorm:"column:number"`
	ProjectID int64     `gorm:"column:project_id"`
	ItemID    int64     `gorm:"column:item_id"`
	Event     string    `gorm:"column:event"`
	At        time.Time `gorm:"column:at"`
	Text      string    `gorm:"column:text"`
	Data      string    `gorm:"column:data"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func (f *handleFixture) storedNotices(t *testing.T) []handleNoticeRow {
	t.Helper()
	var rows []handleNoticeRow
	if err := f.db.Raw(
		"SELECT number, project_id, item_id, event, at, text, data, created_at FROM notifications ORDER BY number",
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	return rows
}

func (f *handleFixture) recipientsOf(t *testing.T, number int64) []session.SessionID {
	t.Helper()
	var rows []struct {
		SessionID int64 `gorm:"column:session_id"`
	}
	if err := f.db.Raw(
		"SELECT session_id FROM notification_recipients WHERE number = ? ORDER BY session_id",
		number,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read recipients of notification %d: %v", number, err)
	}
	out := make([]session.SessionID, len(rows))
	for i, row := range rows {
		out[i] = session.SessionID(row.SessionID)
	}
	return out
}

func (f *handleFixture) positionCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.db.Raw("SELECT count(*) FROM notify_positions").Scan(&count).Error; err != nil {
		t.Fatalf("count notify_positions: %v", err)
	}
	return count
}

type expectedNotice struct {
	Event      string
	Project    external.ProjectID
	Item       ledger.ItemID
	At         time.Time
	Text       string
	Recipients []session.SessionID
	Data       string
}

func (f *handleFixture) requireNotices(t *testing.T, want ...expectedNotice) {
	t.Helper()
	rows := f.storedNotices(t)
	if len(rows) != len(want) {
		t.Fatalf("notification count = %d, want %d: %+v", len(rows), len(want), rows)
	}
	for i, expected := range want {
		row := rows[i]
		if row.Number != int64(i+1) {
			t.Errorf("notification %d number = %d, want %d", i, row.Number, i+1)
		}
		if row.ProjectID != int64(expected.Project) {
			t.Errorf("notification %d project_id = %d, want %d", row.Number, row.ProjectID, expected.Project)
		}
		if row.ItemID != int64(expected.Item) {
			t.Errorf("notification %d item_id = %d, want %d", row.Number, row.ItemID, expected.Item)
		}
		if row.Event != expected.Event {
			t.Errorf("notification %d event = %q, want %q", row.Number, row.Event, expected.Event)
		}
		if !row.At.Equal(expected.At.UTC()) {
			t.Errorf("notification %d at = %v, want %v", row.Number, row.At, expected.At.UTC())
		}
		if row.Text != expected.Text {
			t.Errorf("notification %d text = %q, want %q", row.Number, row.Text, expected.Text)
		}
		if row.Data != expected.Data {
			t.Errorf("notification %d data = %s, want %s", row.Number, row.Data, expected.Data)
		}
		if !row.CreatedAt.Equal(f.clock.Now().UTC()) {
			t.Errorf("notification %d created_at = %v, want %v", row.Number, row.CreatedAt, f.clock.Now().UTC())
		}
		if got := f.recipientsOf(t, row.Number); !slices.Equal(got, expected.Recipients) {
			t.Errorf("notification %d recipients = %v, want %v", row.Number, got, expected.Recipients)
		}
	}
	if count := f.positionCount(t); count != 0 {
		t.Errorf("handler wrote %d notify_positions rows, want 0", count)
	}
}

func handleData(t *testing.T, value any) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal change data: %v", err)
	}
	return body
}

func requireFactOnlyText(t *testing.T, text string) {
	t.Helper()
	for _, bad := range []string{"architect-a", "engineer-1", "engineer-2", "next", "please", "should"} {
		if strings.Contains(text, bad) {
			t.Errorf("notification text contains %q: %q", bad, text)
		}
	}
}

func (f *handleFixture) failAll(err error) {
	f.led.setAllErrors(err)
	f.ext.setGetErr(err)
}

func (f *handleFixture) expectLedgerError(t *testing.T, sentinel error, c ledger.Change) {
	t.Helper()
	before := dbtest.Dump(t, f.db)
	err := f.runLedger(t, c)
	if !errors.Is(err, sentinel) {
		t.Errorf("ledgerChange error = %v, want %v", err, sentinel)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("failed ledgerChange changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	f.requireNotices(t)
}

func (f *handleFixture) expectExternalError(t *testing.T, sentinel error, c external.Change) {
	t.Helper()
	before := dbtest.Dump(t, f.db)
	err := f.runExternal(t, c)
	if !errors.Is(err, sentinel) {
		t.Errorf("externalChange error = %v, want %v", err, sentinel)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("failed externalChange changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	f.requireNotices(t)
}

// TestHandleEvents_REQNotice020_REQNotice021 checks every notification event
// except anomaly is saved with its number, time, item, body, recipients and
// data, and that the bodies contain facts only.
func TestHandleEvents_REQNotice020_REQNotice021(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(t *testing.T, f *handleFixture) expectedNotice
	}{
		{
			name: "dependency-met",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 1, 0, 0, time.FixedZone("CST", 8*3600))
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				waiting := ledger.Item{
					ID: 15, Parent: 9, Project: 2, Kind: ledger.KindUnit,
					Title: "Use default on truncation", Issue: 41,
					Owner: 30, Assignee: 40, Dispatched: true, Status: ledger.EventApproved,
				}
				cause := ledger.Item{
					ID: 12, Project: 2, Kind: ledger.KindUnit,
					Title: "Record landing event", Issue: 40,
					Owner: 50, Assignee: 40, Status: ledger.EventLanded,
				}
				f.led.putItem(waiting)
				f.led.putItem(cause)
				change := ledger.Change{
					Seq: 1, Project: 2, Item: waiting.ID, Kind: ledger.ChangeDependencyMet,
					At: at, By: 60,
					Data: handleData(t, ledger.DependencyData{
						Step: ledger.StepStart, CausedByItem: cause.ID, CausedByEvent: ledger.EventLanded,
					}),
				}
				f.mustLedger(t, "dependency-met", change)
				return expectedNotice{
					Event:   recipients.EventDependencyMet,
					Project: 2, Item: waiting.ID, At: at,
					Text: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking start are all satisfied\n" +
						"Cause: Unit 12 (example/app#40 Record landing event) Landed",
					Recipients: []session.SessionID{40},
					Data:       `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Approved"}}`,
				}
			},
		},
		{
			name: "dependency-unmet across projects",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 2, 0, 0, time.UTC)
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.ext.putProject(external.Project{ID: 3, Name: "other/repo", Target: "main"})
				waiting := ledger.Item{
					ID: 15, Parent: 9, Project: 2, Kind: ledger.KindUnit,
					Title: "Use default on truncation", Issue: 41,
					Owner: 30, Assignee: 40, Dispatched: true, Status: ledger.EventApproved,
				}
				cause := ledger.Item{
					ID: 7, Project: 3, Kind: ledger.KindUnit,
					Title: "Fix check script", Issue: 3, Owner: 50, Status: ledger.EventCompleted,
				}
				f.led.putItem(waiting)
				f.led.putItem(cause)
				change := ledger.Change{
					Seq: 1, Project: 2, Item: waiting.ID, Kind: ledger.ChangeDependencyUnmet,
					At: at, By: 40,
					Data: handleData(t, ledger.DependencyData{
						Step: ledger.StepBoard, CausedByItem: cause.ID, CausedByEvent: ledger.EventCompleted,
					}),
				}
				f.mustLedger(t, "dependency-unmet", change)
				return expectedNotice{
					Event:   recipients.EventDependencyUnmet,
					Project: 2, Item: waiting.ID, At: at,
					Text: "Unit 15 (example/app#41 Use default on truncation): dependencies blocking boarding are no longer satisfied\n" +
						"Cause: Unit 7 (other/repo#3 Fix check script) Completed",
					Recipients: []session.SessionID{40},
					Data:       `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Approved"}}`,
				}
			},
		},
		{
			name: "unit-landed",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 3, 0, 0, time.UTC)
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				item := ledger.Item{
					ID: 12, Parent: 9, Project: 2, Kind: ledger.KindUnit,
					Title: "Use default on truncation", Issue: 41,
					Owner: 30, Assignee: 40, Status: ledger.EventLanded,
				}
				f.led.putItem(item)
				f.led.putEvents(item.ID, ledger.EventRecord{
					ID: 101, Item: item.ID, At: at, Event: ledger.EventLanded,
					Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
				})
				change := ledger.Change{
					Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 101, At: at,
					Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
				}
				f.mustLedger(t, "unit-landed", change)
				return expectedNotice{
					Event:   recipients.EventUnitLanded,
					Project: 2, Item: item.ID, At: at,
					Text:       "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d",
					Recipients: []session.SessionID{40},
					Data:       `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"}}`,
				}
			},
		},
		{
			name: "task-units-ended",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 4, 0, 0, time.UTC)
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				task := ledger.Item{
					ID: 9, Project: 2, Kind: ledger.KindTask,
					Title: "Delivery notice", Issue: 50, Owner: 30, Status: ledger.EventStarted,
				}
				f.led.putItem(task)
				f.led.putSummary(task.ID, "6 units, 5 landed, 1 withdrawn")
				change := ledger.Change{
					Seq: 1, Project: 2, Item: task.ID, Kind: ledger.ChangeChildrenEnded, At: at,
				}
				f.mustLedger(t, "task-units-ended", change)
				return expectedNotice{
					Event:   recipients.EventTaskUnitsEnded,
					Project: 2, Item: task.ID, At: at,
					Text:       "all units of Task 9 (example/app#50 Delivery notice) have ended\n6 units, 5 landed, 1 withdrawn",
					Recipients: []session.SessionID{30},
					Data:       `{"project":"example/app","item":{"kind":"task","title":"Delivery notice","issue":"example/app#50","status":"In progress"}}`,
				}
			},
		},
		{
			name: "unit-ended",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 5, 0, 0, time.UTC)
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				item := ledger.Item{
					ID: 12, Project: 2, Kind: ledger.KindUnit,
					Title: "Use default on truncation", Issue: 41,
					Owner: 30, Assignee: 40, Status: ledger.EventWithdrawn,
				}
				f.led.putItem(item)
				f.led.putEvents(item.ID, ledger.EventRecord{
					ID: 102, Item: item.ID, At: at, Event: ledger.EventWithdrawn,
					Note: "plan no longer needed", ChangesStatus: true,
				})
				change := ledger.Change{
					Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 102, At: at,
					Data: handleData(t, ledger.EventData{Event: ledger.EventWithdrawn}),
				}
				f.mustLedger(t, "unit-ended", change)
				return expectedNotice{
					Event:   recipients.EventUnitEnded,
					Project: 2, Item: item.ID, At: at,
					Text:       "Unit 12 (example/app#41 Use default on truncation) ended: Withdrawn\nReason: plan no longer needed",
					Recipients: []session.SessionID{30},
					Data:       `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Withdrawn"}}`,
				}
			},
		},
		{
			name: "issue-comment",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 6, 0, 0, time.UTC)
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				item := ledger.Item{
					ID: 12, Project: 2, Kind: ledger.KindUnit,
					Title: "Use default on truncation", Issue: 41,
					Owner: 30, Assignee: 40, Status: ledger.EventApproved,
				}
				f.led.putItem(item)
				f.led.putByIssue(2, item.Issue, item)
				change := external.Change{
					Seq: 1, ProjectID: 2, Kind: external.ChangeIssueComment, At: at,
					Data: handleData(t, external.IssueCommentData{
						Issue: item.Issue, CommentID: 9001, Author: "user", Body: "comment body",
						URL: "https://github.com/example/app/issues/41#issuecomment-9001",
					}),
				}
				f.mustExternal(t, "issue-comment", change)
				return expectedNotice{
					Event:   recipients.EventIssueComment,
					Project: 2, Item: item.ID, At: at,
					Text: "Unit 12 (example/app#41 Use default on truncation) has a new issue comment\n" +
						"Author: user\n" +
						"Link: https://github.com/example/app/issues/41#issuecomment-9001\n" +
						"Comment: comment body",
					Recipients: []session.SessionID{30},
					Data:       `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Approved"}}`,
				}
			},
		},
		{
			name: "pending-resolved with item",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 7, 0, 0, time.UTC)
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				item := ledger.Item{
					ID: 12, Project: 2, Kind: ledger.KindUnit,
					Title: "Use default on truncation", Issue: 41,
					Owner: 30, Assignee: 40, Status: ledger.EventStarted,
				}
				f.led.putItem(item)
				f.led.putPending(ledger.Pending{
					ID: 5, Project: 2, Item: item.ID, Kind: ledger.PendingDecision,
					Question: "Deploy to the test environment?", Resolution: "Deploy to the test environment",
					RaisedBy: 60, ResolvedBy: 50, ResolvedAt: at,
				})
				change := ledger.Change{
					Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangePendingResolved,
					Ref: 5, At: at, By: 60,
				}
				f.mustLedger(t, "pending-resolved with item", change)
				filters := f.led.pendingFilters()
				if len(filters) != 1 || filters[0].Pending != 5 {
					t.Errorf("Pendings filters = %+v, want Pending=5 once", filters)
				}
				return expectedNotice{
					Event:   recipients.EventPendingResolved,
					Project: 2, Item: item.ID, At: at,
					Text:       "Pending item 5 has a resolution: Deploy to the test environment?\nResolution: Deploy to the test environment",
					Recipients: []session.SessionID{30, 40},
					Data:       `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"In progress"}}`,
				}
			},
		},
		{
			name: "pending-resolved without item",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 8, 0, 0, time.UTC)
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.putPending(ledger.Pending{
					ID: 6, Project: 2, Kind: ledger.PendingBlocker,
					Question: "Roll back deployment?", Resolution: "Roll back deployment",
					RaisedBy: 60, ResolvedBy: 50, ResolvedAt: at,
				})
				change := ledger.Change{
					Seq: 1, Project: 2, Kind: ledger.ChangePendingResolved,
					Ref: 6, At: at, By: 50,
				}
				f.mustLedger(t, "pending-resolved without item", change)
				if got := f.led.getCount(); got != 0 {
					t.Errorf("ledger.Get calls = %d, want 0", got)
				}
				return expectedNotice{
					Event:   recipients.EventPendingResolved,
					Project: 2, Item: 0, At: at,
					Text:       "Pending item 6 has a resolution: Roll back deployment?\nResolution: Roll back deployment",
					Recipients: []session.SessionID{60},
					Data:       `{"project":"example/app"}`,
				}
			},
		},
		{
			name: "target-ci-failed",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 9, 0, 0, time.UTC)
				commit := "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				item := ledger.Item{
					ID: 12, Project: 2, Kind: ledger.KindUnit,
					Title: "Use default on truncation", Issue: 41,
					Owner: 30, Assignee: 40, Status: ledger.EventLanded,
				}
				f.led.putItem(item)
				f.led.putOwners(2, 40, 30)
				f.led.putUnitOf(2, commit, item.ID)
				change := external.Change{
					Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIFailed, At: at,
					Data: handleData(t, external.TargetCIFailedData{
						Commit: commit, Failed: []string{"build", "test"},
						URL: "https://github.com/example/app/actions/runs/123",
					}),
				}
				f.mustExternal(t, "target-ci-failed", change)
				wantKeys := []unitOfKey{{project: 2, commit: commit}}
				if got := f.led.unitOfKeys(); !slices.Equal(got, wantKeys) {
					t.Errorf("UnitOf calls = %+v, want %+v", got, wantKeys)
				}
				if got := f.led.getCount(); got != 1 {
					t.Errorf("ledger.Get calls = %d, want 1", got)
				}
				return expectedNotice{
					Event:   recipients.EventTargetCIFailed,
					Project: 2, Item: 0, At: at,
					Text: "Target branch main CI failed\n" +
						"Commit a1b2c3d, in Unit 12 (example/app#41 Use default on truncation)\n" +
						"Failed checks: build, test\n" +
						"Link: https://github.com/example/app/actions/runs/123",
					Recipients: []session.SessionID{30, 40},
					Data:       `{"project":"example/app"}`,
				}
			},
		},
		{
			name: "target-ci-recovered",
			run: func(t *testing.T, f *handleFixture) expectedNotice {
				at := time.Date(2026, 12, 17, 13, 10, 0, 0, time.UTC)
				commit := "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.putOwners(2, 30, 40)
				change := external.Change{
					Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIRecovered, At: at,
					Data: handleData(t, external.TargetCIRecoveredData{Commit: commit}),
				}
				f.mustExternal(t, "target-ci-recovered", change)
				if got := f.led.unitOfCount(); got != 0 {
					t.Errorf("UnitOf calls = %d, want 0", got)
				}
				if got := f.led.getCount(); got != 0 {
					t.Errorf("ledger.Get calls = %d, want 0", got)
				}
				return expectedNotice{
					Event:   recipients.EventTargetCIRecovered,
					Project: 2, Item: 0, At: at,
					Text:       "Target branch main CI recovered\nCommit a1b2c3d",
					Recipients: []session.SessionID{30, 40},
					Data:       `{"project":"example/app"}`,
				}
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHandleFixture(t)
			want := tc.run(t, f)
			requireFactOnlyText(t, want.Text)
			f.requireNotices(t, want)
		})
	}
}

// TestHandleIssueComments_REQNotice007_REQNotice024 checks two comments by
// different authors on one issue produce two increasing notifications, while
// a comment on an unrecorded issue produces none.
func TestHandleIssueComments_REQNotice007_REQNotice024(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventStarted,
	}
	f.led.putItem(item)
	f.led.putByIssue(2, item.Issue, item)
	at1 := time.Date(2026, 12, 17, 13, 11, 0, 0, time.UTC)
	at2 := time.Date(2026, 12, 17, 13, 12, 0, 0, time.UTC)
	at3 := time.Date(2026, 12, 17, 13, 13, 0, 0, time.UTC)

	first := external.Change{
		Seq: 1, ProjectID: 2, Kind: external.ChangeIssueComment, At: at1,
		Data: handleData(t, external.IssueCommentData{
			Issue: 41, CommentID: 1, Author: "user", Body: "first comment",
			URL: "https://github.com/example/app/issues/41#issuecomment-1",
		}),
	}
	f.mustExternal(t, "first comment", first)
	second := external.Change{
		Seq: 2, ProjectID: 2, Kind: external.ChangeIssueComment, At: at2,
		Data: handleData(t, external.IssueCommentData{
			Issue: 41, CommentID: 2, Author: "engineer-1", Body: "second comment",
			URL: "https://github.com/example/app/issues/41#issuecomment-2",
		}),
	}
	f.mustExternal(t, "second comment", second)
	third := external.Change{
		Seq: 3, ProjectID: 2, Kind: external.ChangeIssueComment, At: at3,
		Data: handleData(t, external.IssueCommentData{
			Issue: 99, CommentID: 3, Author: "user", Body: "no item",
			URL: "https://github.com/example/app/issues/99#issuecomment-3",
		}),
	}
	if err := f.runExternal(t, third); err != nil {
		t.Fatalf("unrecorded issue comment: %v", err)
	}

	wantKeys := []issueKey{
		{project: 2, number: 41},
		{project: 2, number: 41},
		{project: 2, number: 99},
	}
	if got := f.led.byIssueKeys(); !slices.Equal(got, wantKeys) {
		t.Errorf("ByIssue calls = %+v, want %+v", got, wantKeys)
	}
	data := `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"In progress"}}`
	f.requireNotices(t,
		expectedNotice{
			Event:   recipients.EventIssueComment,
			Project: 2, Item: item.ID, At: at1,
			Text: "Unit 12 (example/app#41 Use default on truncation) has a new issue comment\n" +
				"Author: user\n" +
				"Link: https://github.com/example/app/issues/41#issuecomment-1\n" +
				"Comment: first comment",
			Recipients: []session.SessionID{30},
			Data:       data,
		},
		expectedNotice{
			Event:   recipients.EventIssueComment,
			Project: 2, Item: item.ID, At: at2,
			Text: "Unit 12 (example/app#41 Use default on truncation) has a new issue comment\n" +
				"Author: engineer-1\n" +
				"Link: https://github.com/example/app/issues/41#issuecomment-2\n" +
				"Comment: second comment",
			Recipients: []session.SessionID{30},
			Data:       data,
		},
	)
}

// TestHandleTargetCI_REQNotice010_REQNotice022 checks target branch CI failures
// and recoveries notify every owner once through one shared notification, and
// failures report units and commits that belong to no unit.
func TestHandleTargetCI_REQNotice010_REQNotice022(t *testing.T) {
	t.Parallel()
	commit := "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"

	t.Run("failed and recovered share one notification each", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := ledger.Item{
			ID: 12, Project: 2, Kind: ledger.KindUnit,
			Title: "Use default on truncation", Issue: 41,
			Owner: 30, Assignee: 40, Status: ledger.EventLanded,
		}
		ended := ledger.Item{
			ID: 13, Project: 2, Kind: ledger.KindUnit,
			Title: "Ended unit", Issue: 42,
			Owner: 29, Assignee: 28, Status: ledger.EventWithdrawn, Ended: true,
		}
		f.led.putItem(item)
		f.led.putItem(ended)
		f.led.putOwners(2, 30, 29)
		f.led.putUnitOf(2, commit, item.ID)
		failAt := time.Date(2026, 12, 17, 13, 14, 0, 0, time.UTC)
		recoverAt := time.Date(2026, 12, 17, 13, 15, 0, 0, time.UTC)
		failure := external.Change{
			Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIFailed, At: failAt,
			Data: handleData(t, external.TargetCIFailedData{
				Commit: commit, Failed: []string{"build", "test"},
				URL: "https://github.com/example/app/actions/runs/123",
			}),
		}
		f.mustExternal(t, "ci failed", failure)
		recovery := external.Change{
			Seq: 2, ProjectID: 2, Kind: external.ChangeTargetCIRecovered, At: recoverAt,
			Data: handleData(t, external.TargetCIRecoveredData{Commit: commit}),
		}
		f.mustExternal(t, "ci recovered", recovery)
		if got := f.led.unitOfCount(); got != 1 {
			t.Errorf("UnitOf calls = %d, want 1", got)
		}
		if got := f.led.getCount(); got != 1 {
			t.Errorf("ledger.Get calls = %d, want 1", got)
		}
		f.requireNotices(t,
			expectedNotice{
				Event:   recipients.EventTargetCIFailed,
				Project: 2, Item: 0, At: failAt,
				Text: "Target branch main CI failed\n" +
					"Commit a1b2c3d, in Unit 12 (example/app#41 Use default on truncation)\n" +
					"Failed checks: build, test\n" +
					"Link: https://github.com/example/app/actions/runs/123",
				Recipients: []session.SessionID{29, 30},
				Data:       `{"project":"example/app"}`,
			},
			expectedNotice{
				Event:   recipients.EventTargetCIRecovered,
				Project: 2, Item: 0, At: recoverAt,
				Text:       "Target branch main CI recovered\nCommit a1b2c3d",
				Recipients: []session.SessionID{29, 30},
				Data:       `{"project":"example/app"}`,
			},
		)
	})

	t.Run("failed commit without unit", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		commit := "ffffffffffffffffffffffffffffffffffffffff"
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putOwners(2, 30)
		at := time.Date(2026, 12, 17, 13, 16, 0, 0, time.UTC)
		change := external.Change{
			Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIFailed, At: at,
			Data: handleData(t, external.TargetCIFailedData{
				Commit: commit, Failed: []string{"lint"}, URL: "https://github.com/example/app/actions/runs/456",
			}),
		}
		f.mustExternal(t, "ci failed without unit", change)
		wantKeys := []unitOfKey{{project: 2, commit: commit}}
		if got := f.led.unitOfKeys(); !slices.Equal(got, wantKeys) {
			t.Errorf("UnitOf calls = %+v, want %+v", got, wantKeys)
		}
		if got := f.led.getCount(); got != 0 {
			t.Errorf("ledger.Get calls = %d, want 0", got)
		}
		f.requireNotices(t, expectedNotice{
			Event:   recipients.EventTargetCIFailed,
			Project: 2, Item: 0, At: at,
			Text: "Target branch main CI failed\n" +
				"Commit fffffff, not in any unit\n" +
				"Failed checks: lint\n" +
				"Link: https://github.com/example/app/actions/runs/456",
			Recipients: []session.SessionID{30},
			Data:       `{"project":"example/app"}`,
		})
	})
}

// TestHandleUnitWithoutParent_REQNotice023 checks landing a unit without a
// parent saves unit-landed and then unit-ended as two numbered notifications.
func TestHandleUnitWithoutParent_REQNotice023(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventLanded,
	}
	f.led.putItem(item)
	at := time.Date(2026, 12, 17, 13, 17, 0, 0, time.UTC)
	f.led.putEvents(item.ID, ledger.EventRecord{
		ID: 101, Item: item.ID, At: at, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	change := ledger.Change{
		Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 101, At: at,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	f.mustLedger(t, "unit landed without parent", change)
	data := `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"}}`
	f.requireNotices(t,
		expectedNotice{
			Event:   recipients.EventUnitLanded,
			Project: 2, Item: item.ID, At: at,
			Text:       "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d",
			Recipients: []session.SessionID{40},
			Data:       data,
		},
		expectedNotice{
			Event:   recipients.EventUnitEnded,
			Project: 2, Item: item.ID, At: at,
			Text:       "Unit 12 (example/app#41 Use default on truncation) ended: Landed\nCommit a1b2c3d",
			Recipients: []session.SessionID{30},
			Data:       data,
		},
	)
}

// TestHandleEventLookup_REQNotice003_REQNotice006 checks Latest is the last
// status-changing event and a change to a deleted event produces nothing.
func TestHandleEventLookup_REQNotice003_REQNotice006(t *testing.T) {
	t.Parallel()
	commit := "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	earlier := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Hour)
	cases := []struct {
		name        string
		events      []ledger.EventRecord
		ref         int64
		backfilled  bool
		wantNotices int
	}{
		{
			name: "later event without status change keeps latest",
			events: []ledger.EventRecord{
				{ID: 100, Item: 12, Event: ledger.EventLanded, Commit: commit, ChangesStatus: true},
				{ID: 101, Item: 12, Event: ledger.EventStarted, ChangesStatus: false},
			},
			ref: 100, backfilled: true, wantNotices: 2,
		},
		{
			name: "later status-changing event suppresses backfilled landing",
			events: []ledger.EventRecord{
				{ID: 100, Item: 12, Event: ledger.EventLanded, Commit: commit, ChangesStatus: true},
				{ID: 102, Item: 12, Event: ledger.EventCompleted, ChangesStatus: true},
			},
			ref: 100, backfilled: true, wantNotices: 0,
		},
		{
			name: "non-backfilled landing notifies despite later status change",
			events: []ledger.EventRecord{
				{ID: 100, Item: 12, Event: ledger.EventLanded, Commit: commit, ChangesStatus: true},
				{ID: 102, Item: 12, Event: ledger.EventCompleted, ChangesStatus: true},
			},
			ref: 100, backfilled: false, wantNotices: 2,
		},
		{
			name: "backfilled landing precedes later status change in ledger order",
			events: []ledger.EventRecord{
				{ID: 105, Item: 12, At: later, Event: ledger.EventLanded, Commit: commit, Backfilled: true, ChangesStatus: true},
				{ID: 102, Item: 12, At: earlier, Event: ledger.EventCompleted, ChangesStatus: true},
			},
			ref: 105, backfilled: true, wantNotices: 0,
		},
		{
			name: "backfilled landing precedes later non-status event in ledger order",
			events: []ledger.EventRecord{
				{ID: 105, Item: 12, At: later, Event: ledger.EventLanded, Commit: commit, Backfilled: true, ChangesStatus: true},
				{ID: 102, Item: 12, At: earlier, Event: ledger.EventStarted, ChangesStatus: false},
			},
			ref: 105, backfilled: true, wantNotices: 2,
		},
		{
			name: "deleted event produces nothing",
			events: []ledger.EventRecord{
				{ID: 100, Item: 12, Event: ledger.EventLanded, Commit: commit, ChangesStatus: true},
			},
			ref: 999, backfilled: false, wantNotices: 0,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHandleFixture(t)
			f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
			item := ledger.Item{
				ID: 12, Project: 2, Kind: ledger.KindUnit,
				Title: "Use default on truncation", Issue: 41,
				Owner: 30, Assignee: 40, Status: ledger.EventLanded,
			}
			f.led.putItem(item)
			f.led.putEvents(item.ID, tc.events...)
			at := time.Date(2026, 12, 17, 13, 18, 0, 0, time.UTC)
			change := ledger.Change{
				Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent,
				Ref: tc.ref, At: at,
				Data: handleData(t, ledger.EventData{Event: ledger.EventLanded, Backfilled: tc.backfilled}),
			}
			f.mustLedger(t, tc.name, change)
			if tc.wantNotices == 0 {
				f.requireNotices(t)
				return
			}
			data := `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"}}`
			f.requireNotices(t,
				expectedNotice{
					Event:   recipients.EventUnitLanded,
					Project: 2, Item: item.ID, At: at,
					Text:       "Unit 12 (example/app#41 Use default on truncation) landed\nCommit a1b2c3d",
					Recipients: []session.SessionID{40},
					Data:       data,
				},
				expectedNotice{
					Event:   recipients.EventUnitEnded,
					Project: 2, Item: item.ID, At: at,
					Text:       "Unit 12 (example/app#41 Use default on truncation) ended: Landed\nCommit a1b2c3d",
					Recipients: []session.SessionID{30},
					Data:       data,
				},
			)
		})
	}
}

// TestHandleUnlistedLedgerKinds_REQNotice017 checks ledger change kinds outside
// the notification table and unrecognized kinds query nothing and save nothing.
func TestHandleUnlistedLedgerKinds_REQNotice017(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.failAll(errors.New("unlisted kind must not query"))
	changes := []ledger.Change{
		{Seq: 1, Project: 2, Item: 12, Kind: ledger.ChangeEventDeleted, Ref: 101, At: f.clock.Now()},
		{Seq: 2, Project: 2, Item: 12, Kind: ledger.ChangePendingRaised, Ref: 5, At: f.clock.Now()},
		{
			Seq: 3, Project: 2, Item: 12, Kind: ledger.ChangeItemUpdated, At: f.clock.Now(),
			Data: handleData(t, ledger.ItemUpdatedData{Fields: []string{"title"}}),
		},
		{Seq: 4, Project: 2, Item: 12, Kind: "unknown-kind-a", At: f.clock.Now()},
		{Seq: 5, Project: 2, Item: 12, Kind: "unknown-kind-b", At: f.clock.Now()},
	}
	for _, change := range changes {
		if err := f.runLedger(t, change); err != nil {
			t.Errorf("%s: %v", change.Kind, err)
		}
	}
	if f.led.getCount() != 0 || f.led.eventsCount() != 0 || f.led.summaryCount() != 0 ||
		f.led.pendingsCount() != 0 || f.led.byIssueCount() != 0 || f.led.ownersCount() != 0 ||
		f.led.unitOfCount() != 0 || f.ext.getCount() != 0 {
		t.Errorf("unlisted ledger kinds made lower-layer calls")
	}
	f.requireNotices(t)
}

// TestHandleIgnoredLedgerEvents_REQNotice013 checks dispatched, submitted,
// returned, approved, boarded, unboarded and the other ignored events produce
// no notification.
func TestHandleIgnoredLedgerEvents_REQNotice013(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventCreated,
	}
	f.led.putItem(item)
	ignored := []ledger.Event{
		ledger.EventCreated, ledger.EventDispatched, ledger.EventReplanned, ledger.EventStarted,
		ledger.EventSubmitted, ledger.EventReturned, ledger.EventApproved,
		ledger.EventBoarded, ledger.EventUnboarded, ledger.EventReopened,
	}
	records := make([]ledger.EventRecord, len(ignored))
	for i, event := range ignored {
		records[i] = ledger.EventRecord{
			ID: ledger.EventID(100 + i), Item: item.ID, Event: event, ChangesStatus: true,
		}
	}
	f.led.putEvents(item.ID, records...)
	for i, event := range ignored {
		change := ledger.Change{
			Seq: int64(i + 1), Project: 2, Item: item.ID, Kind: ledger.ChangeEvent,
			Ref: int64(100 + i), At: f.clock.Now(),
			Data: handleData(t, ledger.EventData{Event: event}),
		}
		if err := f.runLedger(t, change); err != nil {
			t.Errorf("%s: %v", event, err)
		}
	}
	f.requireNotices(t)
}

// TestHandleExternalChanges_REQNotice007_REQNotice010_REQNotice014_REQNotice017
// checks every external change kind produces notifications only for comments
// on recorded issues and CI failures or recoveries, and that unlisted or
// unrecognized kinds make no query.
func TestHandleExternalChanges_REQNotice007_REQNotice010_REQNotice014_REQNotice017(t *testing.T) {
	t.Parallel()
	t.Run("unlisted kinds make no queries", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.failAll(errors.New("unlisted kind must not query"))
		changes := []external.Change{
			{Seq: 1, ProjectID: 2, Kind: external.ChangeTargetMoved, At: f.clock.Now()},
			{Seq: 2, ProjectID: 2, Kind: external.ChangeTargetCIFinished, At: f.clock.Now()},
			{Seq: 3, ProjectID: 2, Kind: "unknown-kind-a", At: f.clock.Now()},
			{Seq: 4, ProjectID: 2, Kind: "unknown-kind-b", At: f.clock.Now()},
		}
		for _, change := range changes {
			if err := f.runExternal(t, change); err != nil {
				t.Errorf("%s: %v", change.Kind, err)
			}
		}
		if f.led.getCount() != 0 || f.led.byIssueCount() != 0 || f.led.ownersCount() != 0 ||
			f.led.unitOfCount() != 0 || f.ext.getCount() != 0 {
			t.Errorf("unlisted external kinds made lower-layer calls")
		}
		f.requireNotices(t)
	})

	t.Run("comment on unrecorded issue produces nothing", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		change := external.Change{
			Seq: 1, ProjectID: 2, Kind: external.ChangeIssueComment, At: f.clock.Now(),
			Data: handleData(t, external.IssueCommentData{
				Issue: 99, CommentID: 1, Author: "user", Body: "no item",
			}),
		}
		if err := f.runExternal(t, change); err != nil {
			t.Fatalf("%v", err)
		}
		if f.led.byIssueCount() != 1 {
			t.Errorf("ByIssue calls = %d, want 1", f.led.byIssueCount())
		}
		f.requireNotices(t)
	})

	t.Run("CI without owners produces nothing", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		commit := "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		failed := external.Change{
			Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIFailed, At: f.clock.Now(),
			Data: handleData(t, external.TargetCIFailedData{Commit: commit, Failed: []string{"test"}}),
		}
		if err := f.runExternal(t, failed); err != nil {
			t.Fatalf("failed: %v", err)
		}
		recovered := external.Change{
			Seq: 2, ProjectID: 2, Kind: external.ChangeTargetCIRecovered, At: f.clock.Now(),
			Data: handleData(t, external.TargetCIRecoveredData{Commit: commit}),
		}
		if err := f.runExternal(t, recovered); err != nil {
			t.Fatalf("recovered: %v", err)
		}
		if f.led.ownersCount() != 2 {
			t.Errorf("Owners calls = %d, want 2", f.led.ownersCount())
		}
		if f.led.unitOfCount() != 1 {
			t.Errorf("UnitOf calls = %d, want 1", f.led.unitOfCount())
		}
		f.requireNotices(t)
	})
}

// TestHandleLowerErrors checks every lower-layer lookup error is returned
// unchanged without saving a notification or treating an issue as unrecorded.
func TestHandleLowerErrors(t *testing.T) {
	t.Parallel()
	eventData := json.RawMessage(`{"event":"landed","backfilled":false}`)
	dependencyData := json.RawMessage(`{"step":"start","caused_by_item":7,"caused_by_event":"landed","deleted":false}`)
	commentData := json.RawMessage(`{"issue":41,"comment_id":1,"author":"user","body":"x","url":"u"}`)
	failedData := json.RawMessage(`{"commit":"c1234567890","failed":["test"],"url":"u"}`)
	recoveredData := json.RawMessage(`{"commit":"c1234567890"}`)
	item12 := ledger.Item{ID: 12, Project: 2, Kind: ledger.KindUnit, Title: "unit", Issue: 41, Owner: 30, Assignee: 40}
	item15 := ledger.Item{ID: 15, Project: 2, Kind: ledger.KindUnit, Title: "waiter", Issue: 42, Owner: 30, Assignee: 40}
	item7 := ledger.Item{ID: 7, Project: 3, Kind: ledger.KindUnit, Title: "cause", Issue: 3, Owner: 50}
	cases := []struct {
		name     string
		ledger   *ledger.Change
		external *external.Change
		prepare  func(t *testing.T, f *handleFixture, sentinel error)
	}{
		{
			name: "event ledger.Get",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 12, Kind: ledger.ChangeEvent, Ref: 101,
				Data: eventData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.setGetErr(sentinel)
			},
		},
		{
			name: "event ledger.Events",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 12, Kind: ledger.ChangeEvent, Ref: 101,
				Data: eventData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.putItem(item12)
				f.led.setEventsErr(sentinel)
			},
		},
		{
			name: "event external.Get",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 12, Kind: ledger.ChangeEvent, Ref: 101,
				Data: eventData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.putItem(item12)
				f.ext.setGetErr(sentinel)
			},
		},
		{
			name: "children-ended ledger.Summary",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 9, Kind: ledger.ChangeChildrenEnded,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.putItem(ledger.Item{ID: 9, Project: 2, Kind: ledger.KindTask, Title: "task", Owner: 30})
				f.led.setSummaryErr(sentinel)
			},
		},
		{
			name: "pending-resolved ledger.Pendings",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 12, Kind: ledger.ChangePendingResolved, Ref: 5,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.setPendingsErr(sentinel)
			},
		},
		{
			name: "pending-resolved ledger.Get",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 12, Kind: ledger.ChangePendingResolved, Ref: 5,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.putPending(ledger.Pending{ID: 5, Project: 2, Item: 12, Question: "question", RaisedBy: 60})
				f.led.setGetErr(sentinel)
			},
		},
		{
			name: "issue-comment ledger.ByIssue",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeIssueComment, Data: commentData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.setByIssueErr(sentinel)
			},
		},
		{
			name: "issue-comment ledger.ByIssue not-found",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeIssueComment, Data: commentData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.setByIssueErr(apperr.Wrap(apperr.NotFound, sentinel, "issue lookup failed"))
			},
		},
		{
			name: "issue-comment ledger.ByIssue internal",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeIssueComment, Data: commentData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.setByIssueErr(apperr.Wrap(apperr.Internal, sentinel, "database failed"))
			},
		},
		{
			name: "issue-comment external.Get",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeIssueComment, Data: commentData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.putByIssue(2, 41, item12)
				f.ext.setGetErr(sentinel)
			},
		},
		{
			name: "target-ci-failed ledger.Owners",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIFailed, Data: failedData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.setOwnersErr(sentinel)
			},
		},
		{
			name: "target-ci-failed external.Get",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIFailed, Data: failedData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.putOwners(2, 30)
				f.ext.setGetErr(sentinel)
			},
		},
		{
			name: "target-ci-failed ledger.UnitOf",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIFailed, Data: failedData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.putOwners(2, 30)
				f.led.setUnitOfErr(sentinel)
			},
		},
		{
			name: "target-ci-failed ledger.Get",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIFailed, Data: failedData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.putOwners(2, 30)
				f.led.putUnitOf(2, "c1234567890", 12)
				f.led.setGetErr(sentinel)
			},
		},
		{
			name: "target-ci-recovered ledger.Owners",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIRecovered, Data: recoveredData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.setOwnersErr(sentinel)
			},
		},
		{
			name: "target-ci-recovered external.Get",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIRecovered, Data: recoveredData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.putOwners(2, 30)
				f.ext.setGetErr(sentinel)
			},
		},
		{
			name: "dependency waiting item ledger.Get",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 15, Kind: ledger.ChangeDependencyMet, Data: dependencyData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.led.setGetErr(sentinel)
			},
		},
		{
			name: "dependency cause external.Get",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 15, Kind: ledger.ChangeDependencyMet, Data: dependencyData,
			},
			prepare: func(_ *testing.T, f *handleFixture, sentinel error) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.putItem(item15)
				f.led.putItem(item7)
				f.ext.setGetErrFor(3, sentinel)
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHandleFixture(t)
			sentinel := errors.New("lower layer failed")
			tc.prepare(t, f, sentinel)
			if tc.ledger != nil {
				f.expectLedgerError(t, sentinel, *tc.ledger)
				return
			}
			f.expectExternalError(t, sentinel, *tc.external)
		})
	}

	t.Run("pending-resolved with no matching pending", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		before := dbtest.Dump(t, f.db)
		change := ledger.Change{
			Seq: 1, Project: 2, Item: 12, Kind: ledger.ChangePendingResolved, Ref: 77,
		}
		err := f.runLedger(t, change)
		if err == nil {
			t.Fatal("missing pending returned nil error")
		}
		if !strings.Contains(err.Error(), "77") {
			t.Errorf("error %q does not name pending 77", err)
		}
		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("missing pending changed the database")
		}
		f.requireNotices(t)
	})
}

// TestHandleUsesCallerTransaction checks the handler reads and saves through the
// caller's transaction, so rolling that transaction back leaves no notification behind.
func TestHandleUsesCallerTransaction(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventLanded,
	}
	f.led.putItem(item)
	at := time.Date(2026, 12, 17, 13, 19, 0, 0, time.UTC)
	f.led.putEvents(item.ID, ledger.EventRecord{
		ID: 101, Item: item.ID, At: at, Event: ledger.EventLanded,
		Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
	})
	change := ledger.Change{
		Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 101, At: at,
		Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
	}
	before := dbtest.Dump(t, f.db)
	rollback := errors.New("caller rolled back")
	f.led.resetHandles()
	f.ext.resetHandles()
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := f.h.ledgerChange(tx, change); err != nil {
			return err
		}
		f.requireHandlesInTx(t, tx)
		var notifications, recipients int
		if err := tx.Raw("SELECT count(*) FROM notifications").Scan(&notifications).Error; err != nil {
			return err
		}
		if err := tx.Raw("SELECT count(*) FROM notification_recipients").Scan(&recipients).Error; err != nil {
			return err
		}
		if notifications != 2 || recipients != 2 {
			return fmt.Errorf("inside transaction notifications = %d, recipients = %d, want 2 and 2", notifications, recipients)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("transaction error = %v, want %v", err, rollback)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("rollback left data behind:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	f.requireNotices(t)
}

// TestHandleDelayedMetadata checks a handler given delayed metadata stores
// "delayed": true alongside the usual fields for both change sources.
func TestHandleDelayedMetadata(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 13, 30, 0, 0, time.UTC)
	item := ledger.Item{
		ID: 12, Parent: 9, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventLanded,
	}
	wantData := `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"},"delayed":true}`
	t.Run("ledger", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putItem(item)
		f.led.putEvents(item.ID, ledger.EventRecord{
			ID: 301, Item: item.ID, At: at, Event: ledger.EventLanded,
			Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", ChangesStatus: true,
		})
		change := ledger.Change{
			Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeEvent, Ref: 301, At: at,
			Data: handleData(t, ledger.EventData{Event: ledger.EventLanded}),
		}
		if err := f.runLedgerMeta(t, change, storedMetadata{Delayed: true}); err != nil {
			t.Fatalf("ledgerChange: %v", err)
		}
		rows := f.storedNotices(t)
		if len(rows) != 1 || rows[0].Data != wantData {
			t.Fatalf("stored notices = %+v, want one with data %s", rows, wantData)
		}
	})
	t.Run("external", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putItem(item)
		f.led.putByIssue(2, 41, item)
		change := external.Change{
			Seq: 1, ProjectID: 2, Kind: external.ChangeIssueComment, At: at,
			Data: handleData(t, external.IssueCommentData{
				Issue: 41, CommentID: 1, Author: "user", Body: "x", URL: "u",
			}),
		}
		if err := f.runExternalMeta(t, change, storedMetadata{Delayed: true}); err != nil {
			t.Fatalf("externalChange: %v", err)
		}
		rows := f.storedNotices(t)
		if len(rows) != 1 || rows[0].Data != wantData {
			t.Fatalf("stored notices = %+v, want one with data %s", rows, wantData)
		}
		if got := f.recipientsOf(t, rows[0].Number); !slices.Equal(got, []session.SessionID{30}) {
			t.Errorf("recipients = %v, want [30]", got)
		}
	})
}

// TestHandleWaitLoadStarted_REQNotice077 checks a wait-started change for a
// load wait saves one wait-load-started notification for the item owner with
// the item and the registrar's name.
func TestHandleWaitLoadStarted_REQNotice077(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 15, Parent: 9, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventCreated,
	}
	f.led.putItem(item)
	f.led.putWait(ledger.Wait{
		ID: 13, Project: 2, Item: 16, Kind: ledger.WaitLoad,
		Reason: "other wait", StartedBy: 21,
	})
	f.led.putWait(ledger.Wait{
		ID: 12, Project: 2, Item: item.ID, Kind: ledger.WaitLoad,
		Reason: "1m load 34 on 16 cores", StartedBy: 20,
	})
	f.sess.putName(20, "engineer-1")
	at := time.Date(2026, 12, 17, 13, 20, 0, 0, time.UTC)
	change := ledger.Change{
		Seq: 1, Project: 2, Item: item.ID, Kind: ledger.ChangeWaitStarted,
		Ref: 12, At: at, By: 20,
		Data: handleData(t, ledger.WaitStartedData{Kind: ledger.WaitLoad}),
	}
	f.mustLedger(t, "wait-load-started", change)
	f.requireNotices(t, expectedNotice{
		Event:   recipients.EventWaitLoadStarted,
		Project: 2, Item: item.ID, At: at,
		Text: "Unit 15 (example/app#41 Use default on truncation) is waiting for local load\n" +
			"Wait 12\n" +
			"Registered by: engineer-1\n" +
			"Reason: 1m load 34 on 16 cores",
		Recipients: []session.SessionID{30},
		Data:       `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Created"}}`,
	})
}

func (f *handleFixture) panicsLedger(t *testing.T, c ledger.Change) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("ledgerChange did not panic")
		}
	}()
	_ = dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		_ = f.h.ledgerChange(tx, c)
		return nil
	})
}

func (f *handleFixture) panicsExternal(t *testing.T, c external.Change) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("externalChange did not panic")
		}
	}()
	_ = dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		_ = f.h.externalChange(tx, c)
		return nil
	})
}

// TestHandleMalformedDataPanics checks undecodable or null change data panics
// instead of silently skipping the change.
func TestHandleMalformedDataPanics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		ledger   *ledger.Change
		external *external.Change
		prepare  func(f *handleFixture)
	}{
		{
			name: "event with malformed data",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 12, Kind: ledger.ChangeEvent, Ref: 101,
				Data: json.RawMessage(`{`),
			},
			prepare: func(f *handleFixture) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
				f.led.putItem(ledger.Item{ID: 12, Project: 2, Kind: ledger.KindUnit, Title: "unit", Owner: 30, Assignee: 40})
			},
		},
		{
			name: "dependency with null data",
			ledger: &ledger.Change{
				Seq: 1, Project: 2, Item: 15, Kind: ledger.ChangeDependencyMet,
				Data: json.RawMessage(`null`),
			},
		},
		{
			name: "issue-comment with malformed data",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeIssueComment,
				Data: json.RawMessage(`{`),
			},
		},
		{
			name: "target-ci-failed with null data",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIFailed,
				Data: json.RawMessage(`null`),
			},
		},
		{
			name: "target-ci-recovered with malformed data",
			external: &external.Change{
				Seq: 1, ProjectID: 2, Kind: external.ChangeTargetCIRecovered,
				Data: json.RawMessage(`{`),
			},
			prepare: func(f *handleFixture) {
				f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHandleFixture(t)
			if tc.prepare != nil {
				tc.prepare(f)
			}
			before := dbtest.Dump(t, f.db)
			if tc.ledger != nil {
				f.panicsLedger(t, *tc.ledger)
			} else {
				f.panicsExternal(t, *tc.external)
			}
			if after := dbtest.Dump(t, f.db); after != before {
				t.Errorf("panicking change changed the database")
			}
			f.requireNotices(t)
		})
	}
}
