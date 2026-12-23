package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/train"
	"github.com/wangzw/devflow/internal/worker"
)

// TestModuleDeclaration checks the module's name, declared dependencies,
// provision, resources and service options.
func TestModuleDeclaration(t *testing.T) {
	t.Parallel()

	m := Module(Options{})
	if ModuleName != "reconcile" || m.Name != ModuleName {
		t.Fatalf("ModuleName = %q, module name = %q, want %q", ModuleName, m.Name, "reconcile")
	}
	wantRequires := []core.Requirement{
		{Token: (*speeddb.Database)(nil)},
		{Token: (*speedhttp.Router)(nil)},
		{Token: (*external.Service)(nil)},
		{Token: (*session.Service)(nil)},
		{Token: (*ledger.Service)(nil)},
		{Token: (*notify.Service)(nil)},
		{Token: (*train.TargetUnavailableReader)(nil), Optional: true},
		{Token: (*speedlog.Logger)(nil), Optional: true},
	}
	if !reflect.DeepEqual(m.Requires, wantRequires) {
		t.Errorf("Requires = %#v, want %#v", m.Requires, wantRequires)
	}
	wantProvides := []core.Provision{
		{Token: (*Service)(nil)},
		{Token: (*worker.Idler)(nil)},
	}
	if !reflect.DeepEqual(m.Provides, wantProvides) {
		t.Errorf("Provides = %#v, want %#v", m.Provides, wantProvides)
	}
	if m.New == nil {
		t.Error("New is nil")
	}
	wantResources := []any{
		speedhttp.Operations{reconcileListOperation, reconcileDismissOperation},
		reconcileListSpec,
		reconcileDismissSpec,
	}
	if len(m.Resources) != 1+len(wantResources) {
		t.Fatalf("len(Resources) = %d, want %d", len(m.Resources), 1+len(wantResources))
	}
	migrations, ok := m.Resources[0].(speeddb.Migrations)
	if !ok || migrations.FS == nil {
		t.Fatalf("Resources[0] = %#v, want db.Migrations with a filesystem", m.Resources[0])
	}
	if !reflect.DeepEqual(m.Resources[1:], wantResources) {
		t.Errorf("Resources[1:] = %#v, want %#v", m.Resources[1:], wantResources)
	}

	o := Options{Rules: "/etc/devflow/rules.yaml", Interval: 2 * time.Minute, Grace: 10 * time.Minute}
	s := newService(nil, nil, nil, o)
	if s.rules != o.Rules || s.interval != o.Interval || s.grace != o.Grace {
		t.Errorf("newService stored rules=%q interval=%v grace=%v, want %q %v %v",
			s.rules, s.interval, s.grace, o.Rules, o.Interval, o.Grace)
	}
	if s.db != nil || s.external != nil || s.ledger != nil || s.clock != nil {
		t.Errorf("newService stored unexpected nil-field values: db=%v external=%v ledger=%v clock=%v",
			s.db, s.external, s.ledger, s.clock)
	}
}

type moduleTestClock struct {
	now time.Time
}

func (c *moduleTestClock) Now() time.Time {
	return c.now
}

func (c *moduleTestClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}

type moduleTestDatabase struct {
	handle *gorm.DB
}

func (d moduleTestDatabase) DB() *gorm.DB {
	return d.handle
}

func (d moduleTestDatabase) Dialect() speeddb.Dialect {
	return speeddb.SQLite
}

func (d moduleTestDatabase) BlindIndex(plaintext string) string {
	return plaintext
}

func (d moduleTestDatabase) Open(context.Context, string) (*gorm.DB, error) {
	return nil, errors.New("moduleTestDatabase.Open is not used")
}

// TestModuleNew checks that Module.New resolves the database, external and
// ledger services from the registry and stores them with the options.
func TestModuleNew(t *testing.T) {
	t.Parallel()

	handle := dbtest.Open(t, Module(Options{}))
	ext := newFakeExternal()
	led := newFakeLedger()
	notifier := &fakeNotifier{}
	clk := &moduleTestClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	o := Options{Clock: clk, Rules: "/etc/devflow/rules.yaml", Interval: 2 * time.Minute, Grace: 10 * time.Minute}

	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-module-db",
		Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-module-external",
		Provides: []core.Provision{{Token: (*external.Service)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-module-ledger",
		Provides: []core.Provision{{Token: (*ledger.Service)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-module-notify",
		Provides: []core.Provision{{Token: (*notify.Service)(nil)}},
	})
	reg.Supply(moduleTestDatabase{handle: handle}, "test-module-db")
	reg.Supply(ext, "test-module-external")
	reg.Supply(led, "test-module-ledger")
	reg.Supply(notifier, "test-module-notify")

	result, err := Module(o).New(t.Context(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	if _, ok := result.(Service); !ok {
		t.Fatalf("Module.New result %T does not implement Service", result)
	}
	s, ok := result.(*service)
	if !ok {
		t.Fatalf("Module.New result = %T, want *service", result)
	}
	if s.db != handle {
		t.Errorf("constructed db = %v, want %v", s.db, handle)
	}
	if s.clock != clk {
		t.Errorf("constructed clock = %v, want %v", s.clock, clk)
	}
	if s.external != ext {
		t.Errorf("constructed external = %v, want %v", s.external, ext)
	}
	if s.ledger != led {
		t.Errorf("constructed ledger = %v, want %v", s.ledger, led)
	}
	if s.notifier != notifier {
		t.Errorf("constructed notifier = %v, want %v", s.notifier, notifier)
	}
	if s.targetUnavailable != nil {
		t.Errorf("constructed targetUnavailable = %v, want nil without a provider", s.targetUnavailable)
	}
	if s.rules != o.Rules || s.interval != o.Interval || s.grace != o.Grace {
		t.Errorf("constructed rules/interval/grace = %q/%v/%v, want %q/%v/%v",
			s.rules, s.interval, s.grace, o.Rules, o.Interval, o.Grace)
	}
}

// TestModuleTables checks that the module's migrations create the three
// tables with the expected columns.
func TestModuleTables(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	want := map[string][]string{
		"anomalies": {
			"id", "project_id", "kind", "key", "item_id", "since", "text",
			"tell", "basis", "raised_at", "notified_at", "dismissed_at",
			"dismissed_basis", "cleared_at", "raised_to", "dismiss_reason",
			"dismiss_decision",
		},
		"reconcile_gaps":      {"id", "from", "to"},
		"reconcile_positions": {"name", "project_id", "seq", "at"},
	}
	for table, wantColumns := range want {
		if !db.Migrator().HasTable(table) {
			t.Fatalf("table %q was not created", table)
		}
		got := moduleColumns(t, db, table)
		if !slices.Equal(got, wantColumns) {
			t.Errorf("columns of %s = %v, want %v", table, got, wantColumns)
		}
	}
}

// TestModuleDismissedIndex checks that the query for dismissed rows of a
// project is served by the partial index on project_id where dismissed_at is
// set.
func TestModuleDismissedIndex(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	rows, err := db.Raw(`EXPLAIN QUERY PLAN SELECT kind, "key" AS key, dismissed_at FROM anomalies WHERE project_id = ? AND dismissed_at IS NOT NULL`, 1).Rows()
	if err != nil {
		t.Fatalf("explain dismissed query: %v", err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var (
			id, parent, notUsed int
			detail              string
		)
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan explain row: %v", err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read explain rows: %v", err)
	}
	plan := strings.Join(details, " | ")
	if !strings.Contains(plan, "SEARCH") || !strings.Contains(plan, "USING INDEX anomalies_dismissed_project") {
		t.Errorf("dismissed query plan = %q, want SEARCH using index anomalies_dismissed_project", plan)
	}
}

// TestModuleLiveKeyUniqueness checks that a duplicate key fails while a row
// with the same key is live, succeeds after that row is cleared, and that IDs
// are not reused after deletion.
func TestModuleLiveKeyUniqueness(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tell, err := encodeTell([]rules.Role{rules.RoleOwner})
	if err != nil {
		t.Fatalf("encodeTell: %v", err)
	}
	basis, err := encodeBasis("", nil)
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}
	newRow := func(project external.ProjectID, kind Kind, key string) anomalyRow {
		return anomalyRow{
			ProjectID: project,
			Kind:      kind,
			Key:       key,
			Since:     now,
			Text:      "mismatch",
			Tell:      tell,
			Basis:     basis,
		}
	}
	insert := func(row anomalyRow) anomalyRow {
		t.Helper()
		if err := db.Create(&row).Error; err != nil {
			t.Fatalf("insert anomaly %+v: %v", row, err)
		}
		if row.ID == 0 {
			t.Fatalf("insert anomaly: ID is still zero")
		}
		return row
	}

	first := insert(newRow(1, KindIssueUnrecorded, "issue:#1"))
	duplicate := newRow(1, KindIssueUnrecorded, "issue:#1")
	if err := db.Create(&duplicate).Error; err == nil {
		t.Fatalf("inserting a duplicate live key succeeded with ID %d", duplicate.ID)
	}
	insert(newRow(1, KindIssueClosedEarly, "issue:#1"))
	insert(newRow(2, KindIssueUnrecorded, "issue:#1"))

	result := db.Exec("UPDATE anomalies SET cleared_at = ? WHERE id = ?", now.Add(time.Minute), first.ID)
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("clear anomaly %d: err=%v rows=%d", first.ID, result.Error, result.RowsAffected)
	}
	again := insert(newRow(1, KindIssueUnrecorded, "issue:#1"))
	if again.ID <= first.ID {
		t.Errorf("new anomaly after clearing has ID %d, want greater than %d", again.ID, first.ID)
	}

	removed := insert(newRow(1, KindIssueUnrecorded, "issue:#removed"))
	if err := db.Exec("DELETE FROM anomalies WHERE id = ?", removed.ID).Error; err != nil {
		t.Fatalf("delete anomaly %d: %v", removed.ID, err)
	}
	afterDelete := insert(newRow(1, KindIssueUnrecorded, "issue:#after-delete"))
	if afterDelete.ID <= removed.ID {
		t.Errorf("new anomaly after deletion has ID %d, want greater than %d", afterDelete.ID, removed.ID)
	}
}

// TestModuleRecipients checks derived recipients for item and project-wide
// anomalies, including missing roles, duplicate sessions and lookup errors.
func TestModuleRecipients(t *testing.T) {
	t.Parallel()

	items := []ledger.Item{
		{ID: 100, Owner: 7, Assignee: 3},
		{ID: 101, Owner: 5, Assignee: 5},
		{ID: 102, Owner: 4},
		{ID: 103, Assignee: 6},
		{ID: 104},
	}
	cases := []struct {
		name    string
		project external.ProjectID
		item    ledger.ItemID
		tell    []rules.Role
		want    []session.SessionID
	}{
		{name: "owner only", project: 1, item: 100, tell: []rules.Role{rules.RoleOwner}, want: []session.SessionID{7}},
		{name: "assignee only", project: 1, item: 100, tell: []rules.Role{rules.RoleAssignee}, want: []session.SessionID{3}},
		{name: "owner and assignee sorted", project: 1, item: 100, tell: []rules.Role{rules.RoleOwner, rules.RoleAssignee}, want: []session.SessionID{3, 7}},
		{name: "owner and assignee same session", project: 1, item: 101, tell: []rules.Role{rules.RoleOwner, rules.RoleAssignee}, want: []session.SessionID{5}},
		{name: "unit without assignee", project: 1, item: 102, tell: []rules.Role{rules.RoleOwner, rules.RoleAssignee}, want: []session.SessionID{4}},
		{name: "assignee falls back to owner", project: 1, item: 102, tell: []rules.Role{rules.RoleAssignee}, want: []session.SessionID{4}},
		{name: "owner and assignee fallback to owner once", project: 1, item: 102, tell: []rules.Role{rules.RoleOwner, rules.RoleAssignee}, want: []session.SessionID{4}},
		{name: "assignee present excludes owner", project: 1, item: 100, tell: []rules.Role{rules.RoleAssignee}, want: []session.SessionID{3}},
		{name: "assignee same as owner once", project: 1, item: 101, tell: []rules.Role{rules.RoleAssignee}, want: []session.SessionID{5}},
		{name: "assignee fallback with no owner", project: 1, item: 104, tell: []rules.Role{rules.RoleAssignee}, want: []session.SessionID{}},
		{name: "missing owner", project: 1, item: 103, tell: []rules.Role{rules.RoleOwner, rules.RoleAssignee}, want: []session.SessionID{6}},
		{name: "no owner or assignee", project: 1, item: 104, tell: []rules.Role{rules.RoleOwner, rules.RoleAssignee}, want: []session.SessionID{}},
		{name: "empty tell", project: 1, item: 100, tell: nil, want: []session.SessionID{}},
		{name: "unknown role", project: 1, item: 100, tell: []rules.Role{"other"}, want: []session.SessionID{}},
		{name: "project owners sorted and deduplicated", project: 1, tell: []rules.Role{rules.RoleOwner}, want: []session.SessionID{2, 4, 9}},
		{name: "project scope assignee only", project: 1, tell: []rules.Role{rules.RoleAssignee}, want: []session.SessionID{}},
		{name: "project scope owner only", project: 1, tell: []rules.Role{rules.RoleOwner}, want: []session.SessionID{2, 4, 9}},
		{name: "project with no items", project: 2, tell: []rules.Role{rules.RoleOwner}, want: []session.SessionID{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			led := newFakeLedger()
			for _, it := range items {
				led.putItem(it)
			}
			led.putOwners(1, 9, 2, 9, 0, 4)
			s := newService(nil, newFakeExternal(), led, Options{})
			tx := &gorm.DB{}

			got, err := s.recipients(tx, tc.project, tc.item, tc.tell)
			if err != nil {
				t.Fatalf("recipients: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("recipients = %v, want %v", got, tc.want)
			}
			led.mu.Lock()
			getTx, ownersTx := led.getTx, led.ownersTx
			led.mu.Unlock()
			if tc.item != 0 && getTx != tx {
				t.Errorf("ledger Get tx = %p, want caller tx %p", getTx, tx)
			}
			if tc.item == 0 && slices.Contains(tc.tell, rules.RoleOwner) && ownersTx != tx {
				t.Errorf("ledger Owners tx = %p, want caller tx %p", ownersTx, tx)
			}
		})
	}

	t.Run("missing item", func(t *testing.T) {
		t.Parallel()
		led := newFakeLedger()
		s := newService(nil, newFakeExternal(), led, Options{})
		tx := &gorm.DB{}
		_, err := s.recipients(tx, 1, 999, []rules.Role{rules.RoleOwner})
		code, ok := apperr.CodeOf(err)
		if !ok || code != apperr.NotFound {
			t.Fatalf("recipients error = %v, want not-found", err)
		}
		led.mu.Lock()
		getTx := led.getTx
		led.mu.Unlock()
		if getTx != tx {
			t.Errorf("ledger Get tx = %p, want caller tx %p", getTx, tx)
		}
	})

	t.Run("item lookup error", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("item lookup failed")
		led := newFakeLedger()
		led.getFn = func(*gorm.DB, ledger.ItemID) (ledger.Item, error) {
			return ledger.Item{}, sentinel
		}
		s := newService(nil, newFakeExternal(), led, Options{})
		_, err := s.recipients(nil, 1, 100, []rules.Role{rules.RoleOwner})
		if !errors.Is(err, sentinel) {
			t.Fatalf("recipients error = %v, want %v", err, sentinel)
		}
	})

	t.Run("owners lookup error", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("owners lookup failed")
		led := newFakeLedger()
		led.ownersFn = func(*gorm.DB, external.ProjectID) ([]session.SessionID, error) {
			return nil, sentinel
		}
		s := newService(nil, newFakeExternal(), led, Options{})
		_, err := s.recipients(nil, 1, 0, []rules.Role{rules.RoleOwner})
		if !errors.Is(err, sentinel) {
			t.Fatalf("recipients error = %v, want %v", err, sentinel)
		}
	})
}

// TestModuleRows checks the JSON column codecs and round trips of the three
// row types through SQLite.
func TestModuleRows(t *testing.T) {
	t.Parallel()

	if got, err := encodeTell(nil); err != nil || got != "[]" {
		t.Errorf("encodeTell(nil) = %q, %v; want %q", got, err, "[]")
	}
	tell, err := encodeTell([]rules.Role{rules.RoleOwner, rules.RoleAssignee})
	if err != nil || tell != `["owner","assignee"]` {
		t.Errorf("encodeTell(roles) = %q, %v; want %q", tell, err, `["owner","assignee"]`)
	}
	decodedTell, err := decodeTell(tell)
	if err != nil || !slices.Equal(decodedTell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
		t.Errorf("decodeTell(%q) = %v, %v", tell, decodedTell, err)
	}
	if emptyTell, emptyErr := decodeTell("[]"); emptyErr != nil || len(emptyTell) != 0 || emptyTell == nil {
		t.Errorf("decodeTell([]) = %#v, %v; want non-nil empty slice", emptyTell, emptyErr)
	}
	if _, invalidErr := decodeTell("not-json"); invalidErr == nil {
		t.Error("decodeTell(invalid) returned nil error")
	}

	if got, reasonErr := encodeBasis("reason", nil); reasonErr != nil || got != `{"basis":"reason","tips":[]}` {
		t.Errorf("encodeBasis(reason, nil) = %q, %v; want %q", got, reasonErr, `{"basis":"reason","tips":[]}`)
	}
	basis, err := encodeBasis("item changed", []string{"abc", "def"})
	if err != nil {
		t.Fatalf("encodeBasis: %v", err)
	}
	var basisObject map[string]json.RawMessage
	if unmarshalErr := json.Unmarshal([]byte(basis), &basisObject); unmarshalErr != nil {
		t.Fatalf("basis is not a JSON object: %v", unmarshalErr)
	}
	if _, ok := basisObject["basis"]; !ok {
		t.Errorf("basis JSON %q has no basis field", basis)
	}
	if _, ok := basisObject["tips"]; !ok {
		t.Errorf("basis JSON %q has no tips field", basis)
	}
	decodedBasis, err := decodeBasis(basis)
	if err != nil || decodedBasis.Basis != "item changed" || !slices.Equal(decodedBasis.Tips, []string{"abc", "def"}) {
		t.Errorf("decodeBasis(%q) = %+v, %v", basis, decodedBasis, err)
	}
	if nullTips, nullErr := decodeBasis(`{"basis":"x","tips":null}`); nullErr != nil || nullTips.Tips == nil || len(nullTips.Tips) != 0 {
		t.Errorf("decodeBasis(null tips) = %#v, %v; want non-nil empty slice", nullTips, nullErr)
	}
	if _, invalidBasisErr := decodeBasis("not-json"); invalidBasisErr == nil {
		t.Error("decodeBasis(invalid) returned nil error")
	}

	db := dbtest.Open(t, Module(Options{}))
	base := time.Date(2026, 1, 2, 3, 4, 5, 120_000_000, time.UTC)
	raisedAt := base.Add(time.Minute)
	notifiedAt := base.Add(2 * time.Minute)

	row := anomalyRow{
		ProjectID:  1,
		Kind:       KindIssueClosedEarly,
		Key:        "item:15",
		Since:      base,
		Text:       "issue closed early",
		Tell:       tell,
		Basis:      basis,
		RaisedAt:   &raisedAt,
		NotifiedAt: &notifiedAt,
	}
	if insertErr := db.Create(&row).Error; insertErr != nil {
		t.Fatalf("insert anomaly row: %v", insertErr)
	}
	var loaded anomalyRow
	result := db.Where("id = ?", row.ID).Find(&loaded)
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("load anomaly row: err=%v rows=%d", result.Error, result.RowsAffected)
	}
	if loaded.ID != row.ID || loaded.ProjectID != 1 || loaded.Kind != KindIssueClosedEarly || loaded.Key != "item:15" {
		t.Errorf("loaded identity = %+v, want ID=%d project=1 kind=%s key=item:15", loaded, row.ID, KindIssueClosedEarly)
	}
	if loaded.ItemID != nil {
		t.Errorf("loaded ItemID = %v, want nil", *loaded.ItemID)
	}
	if !loaded.Since.Equal(base) || loaded.Text != row.Text || loaded.Tell != tell || loaded.Basis != basis {
		t.Errorf("loaded fields = %+v, want since=%v text=%q tell=%q basis=%q", loaded, base, row.Text, tell, basis)
	}
	if loaded.RaisedAt == nil || !loaded.RaisedAt.Equal(raisedAt) {
		t.Errorf("loaded RaisedAt = %v, want %v", loaded.RaisedAt, raisedAt)
	}
	if loaded.NotifiedAt == nil || !loaded.NotifiedAt.Equal(notifiedAt) {
		t.Errorf("loaded NotifiedAt = %v, want %v", loaded.NotifiedAt, notifiedAt)
	}
	if loaded.DismissedAt != nil || loaded.DismissedBasis != nil || loaded.ClearedAt != nil {
		t.Errorf("loaded nullable fields = dismissedAt=%v dismissedBasis=%v clearedAt=%v, want nil",
			loaded.DismissedAt, loaded.DismissedBasis, loaded.ClearedAt)
	}
	loadedTell, err := decodeTell(loaded.Tell)
	if err != nil {
		t.Fatalf("decodeTell loaded row: %v", err)
	}
	if !slices.Equal(loadedTell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
		t.Errorf("loaded tell = %v, want owner and assignee", loadedTell)
	}
	loadedBasis, err := decodeBasis(loaded.Basis)
	if err != nil {
		t.Fatalf("decodeBasis loaded row: %v", err)
	}
	if loadedBasis.Basis != decodedBasis.Basis || !slices.Equal(loadedBasis.Tips, decodedBasis.Tips) {
		t.Errorf("loaded basis = %+v, want %+v", loadedBasis, decodedBasis)
	}
	anomaly := loaded.anomaly()
	if anomaly.ID != loaded.ID || anomaly.Project != 1 || anomaly.Kind != loaded.Kind || anomaly.Item != nil || anomaly.Text != loaded.Text || !anomaly.Since.Equal(base) {
		t.Errorf("anomaly = %+v, want fields from row with nil item", anomaly)
	}

	dismissedAt := base.Add(3 * time.Minute)
	dismissedBasis, err := encodeBasis("known issue", []string{"tip1", "tip2"})
	if err != nil {
		t.Fatalf("encodeBasis dismissed: %v", err)
	}
	rowWithItem := anomalyRow{
		ProjectID:      1,
		Kind:           KindOverdue,
		Key:            "rule:overdue:15",
		ItemID:         itemIDPointer(42),
		Since:          base.Add(4 * time.Minute),
		Text:           "overdue",
		Tell:           tell,
		Basis:          basis,
		DismissedAt:    &dismissedAt,
		DismissedBasis: &dismissedBasis,
	}
	if insertItemErr := db.Create(&rowWithItem).Error; insertItemErr != nil {
		t.Fatalf("insert anomaly row with item: %v", insertItemErr)
	}
	var loadedItem anomalyRow
	result = db.Where("id = ?", rowWithItem.ID).Find(&loadedItem)
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("load anomaly row with item: err=%v rows=%d", result.Error, result.RowsAffected)
	}
	if loadedItem.ItemID == nil || *loadedItem.ItemID != 42 {
		t.Fatalf("loaded ItemID = %v, want 42", loadedItem.ItemID)
	}
	itemTell, err := decodeTell(loadedItem.Tell)
	if err != nil || !slices.Equal(itemTell, []rules.Role{rules.RoleOwner, rules.RoleAssignee}) {
		t.Errorf("loaded item tell = %v, %v; want owner and assignee", itemTell, err)
	}
	itemBasis, err := decodeBasis(loadedItem.Basis)
	if err != nil || itemBasis.Basis != decodedBasis.Basis || !slices.Equal(itemBasis.Tips, decodedBasis.Tips) {
		t.Errorf("loaded item basis = %+v, %v; want %+v", itemBasis, err, decodedBasis)
	}
	anomalyWithItem := loadedItem.anomaly()
	if anomalyWithItem.Item == nil || *anomalyWithItem.Item != 42 {
		t.Errorf("anomaly Item = %v, want 42", anomalyWithItem.Item)
	}
	if loadedItem.DismissedBasis == nil {
		t.Fatal("loaded dismissed_basis is nil, want stored basis")
	}
	loadedDismissedBasis, err := decodeBasis(*loadedItem.DismissedBasis)
	if err != nil {
		t.Fatalf("decodeBasis dismissed: %v", err)
	}
	if loadedDismissedBasis.Basis != "known issue" || !slices.Equal(loadedDismissedBasis.Tips, []string{"tip1", "tip2"}) {
		t.Errorf("stored dismissed basis = %+v, want known issue with tip1 and tip2", loadedDismissedBasis)
	}

	from := base
	to := base.Add(time.Hour)
	gap := gapRow{From: from, To: to}
	if err := db.Create(&gap).Error; err != nil {
		t.Fatalf("insert gap row: %v", err)
	}
	var loadedGap gapRow
	result = db.Where("id = ?", gap.ID).Find(&loadedGap)
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("load gap row: err=%v rows=%d", result.Error, result.RowsAffected)
	}
	span := loadedGap.span()
	if !span.From.Equal(from) || !span.To.Equal(to) {
		t.Errorf("gap span = %v, want from %v to %v", span, from, to)
	}

	at := base.Add(5 * time.Minute)
	position := positionRow{Name: positionNameFlow, ProjectID: 1, Seq: 7, At: &at}
	if err := db.Create(&position).Error; err != nil {
		t.Fatalf("insert position row: %v", err)
	}
	var loadedPosition positionRow
	result = db.Where("name = ? AND project_id = ?", positionNameFlow, 1).Find(&loadedPosition)
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("load position row: err=%v rows=%d", result.Error, result.RowsAffected)
	}
	if loadedPosition.Name != positionNameFlow || loadedPosition.ProjectID != 1 || loadedPosition.Seq != 7 || loadedPosition.At == nil || !loadedPosition.At.Equal(at) {
		t.Errorf("loaded position = %+v, want flow project 1 seq 7 at %v", loadedPosition, at)
	}
	duplicatePosition := positionRow{Name: positionNameFlow, ProjectID: 1}
	if err := db.Create(&duplicatePosition).Error; err == nil {
		t.Error("inserting a duplicate position key succeeded")
	}
	if err := db.Create(&positionRow{Name: positionNameFlow, ProjectID: 2, At: &at}).Error; err != nil {
		t.Errorf("inserting position for another project: %v", err)
	}
	if err := db.Exec("INSERT INTO reconcile_positions (name, project_id) VALUES (?, ?)", positionNameAlive, 0).Error; err != nil {
		t.Fatalf("insert position with defaults: %v", err)
	}
	var alive positionRow
	result = db.Where("name = ? AND project_id = ?", positionNameAlive, 0).Find(&alive)
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("load alive position: err=%v rows=%d", result.Error, result.RowsAffected)
	}
	if alive.Seq != 0 || alive.At != nil {
		t.Errorf("alive position defaults: seq=%d at=%v, want 0 and nil", alive.Seq, alive.At)
	}
}

// TestModuleStandInDecision checks that the fake ledger writes decisions in
// the caller's transaction and that the write rolls back with it.
func TestModuleStandInDecision(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	decision := ledger.Decision{
		Project:  1,
		Item:     5,
		Question: "anomaly 7: mismatch",
		Options:  []string{"Handle", "Do not handle"},
		Choice:   "Do not handle",
		Reason:   "known issue",
		Undo:     "No undo is needed after correcting it",
		By:       9,
		At:       now,
	}
	id, err := func() (ledger.DecisionID, error) {
		var got ledger.DecisionID
		err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
			var addErr error
			got, addErr = led.AddDecision(tx, decision)
			return addErr
		})
		return got, err
	}()
	if err != nil {
		t.Fatalf("AddDecision in transaction: %v", err)
	}
	if id == 0 {
		t.Fatal("AddDecision returned ID 0")
	}
	decisions, err := loadStandInDecisions(db)
	if err != nil {
		t.Fatalf("load decisions: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("got %d decisions, want 1", len(decisions))
	}
	got := decisions[0]
	if got.ID != id || got.Project != decision.Project || got.Item != decision.Item || got.Question != decision.Question ||
		!slices.Equal(got.Options, decision.Options) || got.Choice != decision.Choice || got.Reason != decision.Reason ||
		got.Undo != decision.Undo || got.By != decision.By || !got.At.Equal(decision.At) {
		t.Errorf("stored decision = %+v, want %+v", got, decision)
	}

	rollback := errors.New("roll back")
	err = dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		if _, addErr := led.AddDecision(tx, decision); addErr != nil {
			return addErr
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rolled back AddDecision error = %v, want %v", err, rollback)
	}
	decisions, err = loadStandInDecisions(db)
	if err != nil {
		t.Fatalf("load decisions after rollback: %v", err)
	}
	if len(decisions) != 1 {
		t.Errorf("got %d decisions after rollback, want 1", len(decisions))
	}
}

func moduleColumns(t *testing.T, db *gorm.DB, table string) []string {
	t.Helper()
	rows, err := db.Raw("PRAGMA table_info(" + table + ")").Rows()
	if err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal any
			pk         int
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &pk); err != nil {
			t.Fatalf("scan column of %s: %v", table, err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	return names
}

type moduleTestLogProvider struct {
	mu     sync.Mutex
	named  []string
	logger *slog.Logger
}

func (p *moduleTestLogProvider) Named(name string) *slog.Logger {
	p.mu.Lock()
	p.named = append(p.named, name)
	p.mu.Unlock()
	return p.logger.With(speedlog.ModuleAttrKey, name)
}

func (p *moduleTestLogProvider) Redaction() speedlog.Redaction {
	return moduleTestRedaction{}
}

func (p *moduleTestLogProvider) names() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.named)
}

type moduleTestRedaction struct{}

func (moduleTestRedaction) AddKeys(...string) {}

func (moduleTestRedaction) AddPattern(string, speedlog.Matcher) {}

func moduleTestRegistry(t *testing.T, handle *gorm.DB, ext external.Service, led ledger.Service, notifier notify.Service, logger speedlog.Logger) *core.Registry {
	t.Helper()
	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-module-db",
		Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-module-external",
		Provides: []core.Provision{{Token: (*external.Service)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-module-ledger",
		Provides: []core.Provision{{Token: (*ledger.Service)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-module-notify",
		Provides: []core.Provision{{Token: (*notify.Service)(nil)}},
	})
	reg.Supply(moduleTestDatabase{handle: handle}, "test-module-db")
	reg.Supply(ext, "test-module-external")
	reg.Supply(led, "test-module-ledger")
	reg.Supply(notifier, "test-module-notify")
	if logger != nil {
		reg.Register(core.Module{
			Name:     "test-module-log",
			Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
		})
		reg.Supply(logger, "test-module-log")
	}
	return reg
}

// TestModuleLogsScheduledAndImmediateFailures checks the optional module logger receives scheduled and immediate check failure records carrying the module name.
func TestModuleLogsScheduledAndImmediateFailures(t *testing.T) {
	t.Parallel()

	handle := dbtest.Open(t, Module(Options{}), runnerTablesModule(t))
	ext := newFakeExternal()
	led := newFakeLedger()
	notifier := &fakeNotifier{}
	ext.putProject(external.Project{ID: 1, Name: "example/app", Target: "main", RegisteredAt: checkBase.Add(-48 * time.Hour)})
	ext.putList(func(*gorm.DB) ([]external.Project, error) {
		return nil, errors.New("list failed")
	})
	ext.putFactsFn(func(*gorm.DB, external.ProjectID) (external.Facts, error) {
		return external.Facts{}, errors.New("facts failed")
	})
	led.putItem(ledger.Item{
		ID: 10, Project: 1, Kind: ledger.KindTask, Title: "task ten",
		Status: ledger.EventCompleted, Ended: true, EndedAt: checkBase, Owner: 101,
	})
	buf, logger := newTestLogger()
	provider := &moduleTestLogProvider{logger: logger}
	reg := moduleTestRegistry(t, handle, ext, led, notifier, provider)
	clk := newRunnerClock(checkBase)
	rulesPath := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, rulesPath, checkEmptyRulesYAML)
	mod := Module(Options{Clock: clk, Rules: rulesPath, Interval: time.Hour, Grace: time.Hour})

	result, err := mod.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	if err := mod.Start(t.Context(), reg, result); err != nil {
		t.Fatalf("Module.Start: %v", err)
	}
	t.Cleanup(func() { _ = mod.Stop(t.Context(), reg, result) })
	waitRunnerIdle(t, result.(*service))

	led.putChanges(runnerChange(t, 1, 1, 10, ledger.EventCompleted, checkBase))
	led.signalChanges()
	waitForRunner(t, "five-second wait registration", func() bool {
		return clk.hasWaiterAt(checkBase.Add(immediateWait))
	})
	clk.Advance(immediateWait)
	waitForRunner(t, "module failure logs", func() bool {
		text := buf.String()
		return strings.Contains(text, "worker: run failed") && strings.Contains(text, "immediate check failed")
	})
	waitRunnerIdle(t, result.(*service))

	if names := provider.names(); !slices.Contains(names, ModuleName) {
		t.Errorf("log provider named calls = %v, want module name %q", names, ModuleName)
	}
	errorLines := 0
	for _, line := range strings.Split(buf.String(), "\n") {
		if !strings.Contains(line, "level=ERROR") {
			continue
		}
		errorLines++
		if !strings.Contains(line, "module="+ModuleName) {
			t.Errorf("error log line = %q, want module %s", line, ModuleName)
		}
	}
	if errorLines != 2 {
		t.Fatalf("error log lines = %d, want 2:\n%s", errorLines, buf.String())
	}
	logText := buf.String()
	if !strings.Contains(logText, "worker: run failed") || !strings.Contains(logText, "reconcile: immediate check failed") {
		t.Errorf("log = %q, want scheduled and immediate failure records", logText)
	}
}

// TestModuleMissingNotifyReturnsError checks Module.New fails when the registry has no notify service.
func TestModuleMissingNotifyReturnsError(t *testing.T) {
	t.Parallel()

	handle := dbtest.Open(t, Module(Options{}))
	reg := core.New()
	reg.Register(core.Module{Name: "test-module-db", Provides: []core.Provision{{Token: (*speeddb.Database)(nil)}}})
	reg.Register(core.Module{Name: "test-module-external", Provides: []core.Provision{{Token: (*external.Service)(nil)}}})
	reg.Register(core.Module{Name: "test-module-ledger", Provides: []core.Provision{{Token: (*ledger.Service)(nil)}}})
	reg.Supply(moduleTestDatabase{handle: handle}, "test-module-db")
	reg.Supply(newFakeExternal(), "test-module-external")
	reg.Supply(newFakeLedger(), "test-module-ledger")
	if _, err := Module(Options{}).New(t.Context(), reg); err == nil {
		t.Fatal("Module.New succeeded without notify.Service")
	}
}

// TestModuleStartsWithoutLogger checks the module starts when the optional logger is not registered.
func TestModuleStartsWithoutLogger(t *testing.T) {
	t.Parallel()

	handle := dbtest.Open(t, Module(Options{}))
	ext := newFakeExternal()
	led := newFakeLedger()
	notifier := &fakeNotifier{}
	reg := moduleTestRegistry(t, handle, ext, led, notifier, nil)
	clk := newRunnerClock(checkBase)
	rulesPath := filepath.Join(t.TempDir(), "rules.yaml")
	writeRules(t, rulesPath, checkEmptyRulesYAML)
	mod := Module(Options{Clock: clk, Rules: rulesPath, Interval: time.Hour, Grace: time.Hour})
	result, err := mod.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("Module.New without logger: %v", err)
	}
	if err := mod.Start(t.Context(), reg, result); err != nil {
		t.Fatalf("Module.Start without logger: %v", err)
	}
	t.Cleanup(func() { _ = mod.Stop(t.Context(), reg, result) })
	waitForRunner(t, "module without logger idle", result.(*service).Idle)
}
