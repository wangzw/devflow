package reconcile

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

const standInDecisionTable = "stand_in_decisions"

type standInDecisionRow struct {
	ID        int64              `gorm:"column:id;primaryKey;autoIncrement"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	ItemID    ledger.ItemID      `gorm:"column:item_id"`
	Question  string             `gorm:"column:question"`
	Options   string             `gorm:"column:options"`
	Choice    string             `gorm:"column:choice"`
	Reason    string             `gorm:"column:reason"`
	Undo      string             `gorm:"column:undo"`
	By        session.SessionID  `gorm:"column:by_session"`
	At        time.Time          `gorm:"column:at"`
}

func (standInDecisionRow) TableName() string {
	return standInDecisionTable
}

// standInDecisionTableModule returns a test module that creates the table the
// fake ledger's AddDecision writes to.
func standInDecisionTableModule(t testing.TB) core.Module {
	t.Helper()
	return dbtest.Migrations(t, map[string]string{
		"0001_stand_in_decisions.sql": `CREATE TABLE stand_in_decisions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL,
    item_id INTEGER NOT NULL,
    question TEXT NOT NULL,
    options TEXT NOT NULL,
    choice TEXT NOT NULL,
    reason TEXT NOT NULL,
    undo TEXT NOT NULL,
    by_session INTEGER NOT NULL,
    at DATETIME NOT NULL
);`,
	})
}

type fakeLedger struct {
	ledger.Service

	mu            sync.Mutex
	items         map[ledger.ItemID]ledger.Item
	owners        map[external.ProjectID][]session.SessionID
	getFn         func(tx *gorm.DB, id ledger.ItemID) (ledger.Item, error)
	ownersFn      func(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error)
	addDecisionFn func(tx *gorm.DB, d ledger.Decision) (ledger.DecisionID, error)

	getCalls      int
	ownersCalls   int
	decisionCalls int
	getTx         *gorm.DB
	ownersTx      *gorm.DB
}

func newFakeLedger() *fakeLedger {
	return &fakeLedger{
		items:  make(map[ledger.ItemID]ledger.Item),
		owners: make(map[external.ProjectID][]session.SessionID),
	}
}

func (f *fakeLedger) putItem(it ledger.Item) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.items == nil {
		f.items = make(map[ledger.ItemID]ledger.Item)
	}
	f.items[it.ID] = it
}

func (f *fakeLedger) putOwners(project external.ProjectID, ids ...session.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners == nil {
		f.owners = make(map[external.ProjectID][]session.SessionID)
	}
	f.owners[project] = append([]session.SessionID(nil), ids...)
}

func (f *fakeLedger) Get(tx *gorm.DB, id ledger.ItemID) (ledger.Item, error) {
	f.mu.Lock()
	f.getCalls++
	f.getTx = tx
	fn := f.getFn
	it, ok := f.items[id]
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, id)
	}
	if !ok {
		return ledger.Item{}, apperr.New(apperr.NotFound, "条目 %d 不存在", id)
	}
	return it, nil
}

func (f *fakeLedger) Owners(tx *gorm.DB, project external.ProjectID) ([]session.SessionID, error) {
	f.mu.Lock()
	f.ownersCalls++
	f.ownersTx = tx
	fn := f.ownersFn
	ids := append([]session.SessionID(nil), f.owners[project]...)
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, project)
	}
	return ids, nil
}

func (f *fakeLedger) AddDecision(tx *gorm.DB, d ledger.Decision) (ledger.DecisionID, error) {
	f.mu.Lock()
	f.decisionCalls++
	fn := f.addDecisionFn
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, d)
	}
	options := d.Options
	if options == nil {
		options = []string{}
	}
	encoded, err := json.Marshal(options)
	if err != nil {
		return 0, err
	}
	row := standInDecisionRow{
		ProjectID: d.Project,
		ItemID:    d.Item,
		Question:  d.Question,
		Options:   string(encoded),
		Choice:    d.Choice,
		Reason:    d.Reason,
		Undo:      d.Undo,
		By:        d.By,
		At:        d.At,
	}
	if err := tx.Create(&row).Error; err != nil {
		return 0, err
	}
	return ledger.DecisionID(row.ID), nil
}

func loadStandInDecisions(tx *gorm.DB) ([]ledger.Decision, error) {
	var rows []standInDecisionRow
	if err := tx.Table(standInDecisionTable).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]ledger.Decision, 0, len(rows))
	for _, row := range rows {
		var options []string
		if err := json.Unmarshal([]byte(row.Options), &options); err != nil {
			return nil, err
		}
		out = append(out, ledger.Decision{
			ID:       ledger.DecisionID(row.ID),
			Project:  row.ProjectID,
			Item:     row.ItemID,
			Question: row.Question,
			Options:  options,
			Choice:   row.Choice,
			Reason:   row.Reason,
			Undo:     row.Undo,
			By:       row.By,
			At:       row.At,
		})
	}
	return out, nil
}

type outageCall struct {
	Project external.ProjectID
	Since   time.Time
	Tx      *gorm.DB
}

type fakeExternal struct {
	external.Service

	mu          sync.Mutex
	outages     map[external.ProjectID][]external.Outage
	outagesFn   func(tx *gorm.DB, project external.ProjectID, since time.Time) ([]external.Outage, error)
	outageCalls []outageCall
}

func newFakeExternal() *fakeExternal {
	return &fakeExternal{outages: make(map[external.ProjectID][]external.Outage)}
}

func (f *fakeExternal) putOutages(project external.ProjectID, outages ...external.Outage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.outages == nil {
		f.outages = make(map[external.ProjectID][]external.Outage)
	}
	f.outages[project] = append([]external.Outage(nil), outages...)
}

func (f *fakeExternal) Outages(tx *gorm.DB, project external.ProjectID, since time.Time) ([]external.Outage, error) {
	f.mu.Lock()
	f.outageCalls = append(f.outageCalls, outageCall{Project: project, Since: since, Tx: tx})
	fn := f.outagesFn
	list := append([]external.Outage(nil), f.outages[project]...)
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, project, since)
	}
	overlapping := make([]external.Outage, 0, len(list))
	for _, outage := range list {
		if !outage.To.IsZero() && !outage.To.After(since) {
			continue
		}
		overlapping = append(overlapping, outage)
	}
	return overlapping, nil
}
