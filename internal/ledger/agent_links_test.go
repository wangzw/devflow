package ledger

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func agentLinksQuery(t *testing.T, f *fixture, filter LinkFilter) []AgentLink {
	t.Helper()
	var links []AgentLink
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		links, err = f.svc.AgentLinks(tx, filter)
		return err
	}); err != nil {
		t.Fatalf("reading agent links: %v", err)
	}
	return links
}

func agentLinksIDs(links []AgentLink) []LinkID {
	ids := make([]LinkID, len(links))
	for i, link := range links {
		ids[i] = link.ID
	}
	return ids
}

func agentLinksInsert(t *testing.T, f *fixture, link AgentLink) AgentLink {
	t.Helper()
	row := agentLinkRowFromAgentLink(link)
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("inserting agent link %+v: %v", link, err)
	}
	return row.agentLink()
}

// TestAgentLinksMigrationTable checks the 0007 migration creates agent_links
// with its columns, NOT NULL constraints, foreign key, and indexes.
func TestAgentLinksMigrationTable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if got := (agentLinkRow{}).TableName(); got != "agent_links" {
		t.Fatalf("agentLinkRow table name = %q, want agent_links", got)
	}

	var applied []string
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT file FROM db_migrations WHERE module = ? AND file = ?`, ModuleName, "0007_agent_links.sql").
			Scan(&applied).Error
	}); err != nil {
		t.Fatalf("reading applied migrations: %v", err)
	}
	if !reflect.DeepEqual(applied, []string{"0007_agent_links.sql"}) {
		t.Fatalf("applied migration = %v, want 0007_agent_links.sql", applied)
	}

	var columns []struct {
		Name    string `gorm:"column:name"`
		NotNull int    `gorm:"column:notnull"`
		PK      int    `gorm:"column:pk"`
	}
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA table_info("agent_links")`).Scan(&columns).Error
	}); err != nil {
		t.Fatalf("reading agent_links columns: %v", err)
	}
	wantColumns := []string{
		"id", "project_id", "item_id", "kind", "ref", "at", "by",
		"removed_at", "removed_by", "remove_reason",
	}
	gotColumns := make([]string, len(columns))
	notNull := make(map[string]int, len(columns))
	for i, column := range columns {
		gotColumns[i] = column.Name
		notNull[column.Name] = column.NotNull
	}
	if !reflect.DeepEqual(gotColumns, wantColumns) {
		t.Fatalf("agent_links columns = %v, want %v", gotColumns, wantColumns)
	}
	if columns[0].PK != 1 {
		t.Errorf("id primary key flag = %d, want 1", columns[0].PK)
	}
	for _, name := range []string{"project_id", "item_id", "kind", "ref", "at", "by", "remove_reason"} {
		if notNull[name] != 1 {
			t.Errorf("column %s NOT NULL flag = %d, want 1", name, notNull[name])
		}
	}
	for _, name := range []string{"removed_at", "removed_by"} {
		if notNull[name] != 0 {
			t.Errorf("column %s NOT NULL flag = %d, want 0", name, notNull[name])
		}
	}

	var foreignKeys []struct {
		Table string `gorm:"column:table"`
		From  string `gorm:"column:from"`
		To    string `gorm:"column:to"`
	}
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA foreign_key_list("agent_links")`).Scan(&foreignKeys).Error
	}); err != nil {
		t.Fatalf("reading agent_links foreign keys: %v", err)
	}
	gotFK := make(map[string]string, len(foreignKeys))
	for _, fk := range foreignKeys {
		gotFK[fk.From] = fk.Table + "." + fk.To
	}
	wantFK := map[string]string{"item_id": "items.id"}
	if !reflect.DeepEqual(gotFK, wantFK) {
		t.Fatalf("agent_links foreign keys = %v, want %v", gotFK, wantFK)
	}

	var indexes []string
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'agent_links' AND name LIKE 'idx_agent_links_%' ORDER BY name`).
			Scan(&indexes).Error
	}); err != nil {
		t.Fatalf("reading agent_links indexes: %v", err)
	}
	wantIndexes := []string{"idx_agent_links_active_ref", "idx_agent_links_item", "idx_agent_links_project"}
	if !reflect.DeepEqual(indexes, wantIndexes) {
		t.Fatalf("agent_links indexes = %v, want %v", indexes, wantIndexes)
	}
	for index, want := range map[string][]string{
		"idx_agent_links_item":       {"item_id"},
		"idx_agent_links_project":    {"project_id"},
		"idx_agent_links_active_ref": {"kind", "ref"},
	} {
		var rows []struct {
			Seqno int    `gorm:"column:seqno"`
			Name  string `gorm:"column:name"`
		}
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Raw(fmt.Sprintf(`PRAGMA index_info("%s")`, index)).Scan(&rows).Error
		}); err != nil {
			t.Fatalf("reading index %s columns: %v", index, err)
		}
		got := make([]string, len(rows))
		for i, row := range rows {
			if row.Seqno != i {
				t.Fatalf("index %s column %d has seqno %d, want %d", index, i, row.Seqno, i)
			}
			got[i] = row.Name
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("index %s columns = %v, want %v", index, got, want)
		}
	}
	var activeSQL string
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_agent_links_active_ref'`).
			Scan(&activeSQL).Error
	}); err != nil {
		t.Fatalf("reading active ref index definition: %v", err)
	}
	if !strings.Contains(activeSQL, "WHERE removed_at IS NULL") {
		t.Errorf("active ref index definition = %q, want partial index on removed_at IS NULL", activeSQL)
	}

	item := queryAddItem(t, f, itemRow{ProjectID: 1, Kind: KindUnit, Title: "unit"})
	at := f.clock.Now()
	if err := f.db.Exec(`INSERT INTO agent_links (project_id, item_id, kind, ref, at, "by") VALUES (1, ?, 'workflow', 'wf_fk', ?, 1)`, ItemID(999999), at).Error; err == nil {
		t.Error("inserting agent link with a missing item succeeded, want foreign key failure")
	}
	if err := f.db.Exec(`INSERT INTO agent_links (project_id, item_id, kind, ref, at, "by") VALUES (NULL, ?, 'workflow', 'wf_null', ?, 1)`, item, at).Error; err == nil {
		t.Error("inserting agent link with NULL project_id succeeded, want NOT NULL failure")
	}
	if err := f.db.Exec(`INSERT INTO agent_links (project_id, item_id, kind, ref, at, "by") VALUES (1, ?, 'workflow', 'wf_default', ?, 1)`, item, at).Error; err != nil {
		t.Fatalf("inserting agent link with default removal columns: %v", err)
	}
	var stored struct {
		RemovedAtNull int    `gorm:"column:removed_at_null"`
		RemovedByNull int    `gorm:"column:removed_by_null"`
		RemoveReason  string `gorm:"column:remove_reason"`
	}
	if err := f.db.Raw(`SELECT removed_at IS NULL AS removed_at_null, removed_by IS NULL AS removed_by_null, remove_reason
		FROM agent_links WHERE ref = 'wf_default'`).Scan(&stored).Error; err != nil {
		t.Fatalf("reading default removal columns: %v", err)
	}
	if stored.RemovedAtNull != 1 || stored.RemovedByNull != 1 || stored.RemoveReason != "" {
		t.Errorf("default removal columns = %+v, want NULL, NULL, empty reason", stored)
	}
}

// TestAgentLinksMigrationUpgrade checks upgrading a 0006 database applies 0007
// and keeps existing records.
func TestAgentLinksMigrationUpgrade(t *testing.T) {
	t.Parallel()
	wantMigrations := []string{
		"0001_create.sql", "0002_events_commit_at.sql", "0003_reported_content.sql",
		"0004_event_sizes.sql", "0005_waits.sql", "0006_metrics_project_at.sql",
		"0007_agent_links.sql", "0008_introduced_by.sql", "0009_origin_traces.sql",
		"0010_event_changes.sql", "0011_pending_session.sql",
	}
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openMigrationsAt(t, path, ledgerMigrationsThrough(t, "0006_metrics_project_at.sql"))
	if got := metricsAppliedMigrations(t, old); !reflect.DeepEqual(got, wantMigrations[:6]) {
		t.Fatalf("pre-upgrade migrations = %v, want %v", got, wantMigrations[:6])
	}
	var before int64
	if err := old.Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'agent_links'`).Scan(&before).Error; err != nil {
		t.Fatalf("checking pre-upgrade agent_links table: %v", err)
	}
	if before != 0 {
		t.Fatalf("agent_links table rows before upgrade = %d, want 0", before)
	}

	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	oldItem := itemRow{ProjectID: 7, Kind: KindUnit, Title: "legacy unit"}
	if err := old.Create(&oldItem).Error; err != nil {
		t.Fatalf("seeding item: %v", err)
	}
	oldWait := waitRowFromWait(Wait{
		Project: 7, Item: oldItem.ID, Kind: WaitLoad, Reason: "legacy wait", StartedAt: at, StartedBy: 3,
	})
	if err := old.Create(&oldWait).Error; err != nil {
		t.Fatalf("seeding wait: %v", err)
	}
	closeOld()

	clk := testclock.New(at)
	db, _ := openMigrationsAt(t, path, Module(Options{Clock: clk}))
	if got := metricsAppliedMigrations(t, db); !reflect.DeepEqual(got, wantMigrations) {
		t.Fatalf("upgraded migrations = %v, want %v", got, wantMigrations)
	}

	var items []itemRow
	if err := db.Where("id = ?", oldItem.ID).Find(&items).Error; err != nil {
		t.Fatalf("reading upgraded items: %v", err)
	}
	if len(items) != 1 || items[0].ProjectID != 7 || items[0].Kind != KindUnit || items[0].Title != "legacy unit" {
		t.Errorf("upgraded items = %+v, want legacy unit in project 7", items)
	}
	var waits []waitRow
	if err := db.Where("id = ?", oldWait.ID).Find(&waits).Error; err != nil {
		t.Fatalf("reading upgraded waits: %v", err)
	}
	if len(waits) != 1 || waits[0].ProjectID != 7 || loadItemIDValue(waits[0].ItemID) != oldItem.ID ||
		waits[0].Kind != WaitLoad || waits[0].Reason != "legacy wait" || waits[0].StartedBy != 3 ||
		!waits[0].StartedAt.Equal(at) {
		t.Errorf("upgraded waits = %+v, want seeded load wait", waits)
	}
	var links int64
	if err := db.Table("agent_links").Count(&links).Error; err != nil {
		t.Fatalf("counting upgraded agent_links: %v", err)
	}
	if links != 0 {
		t.Errorf("upgraded agent_links count = %d, want 0", links)
	}
}

// TestAgentLinksRoundTrip checks field round trips before and after removal,
// UTC conversion, defaults, and visibility inside the caller's transaction.
func TestAgentLinksRoundTrip(t *testing.T) {
	t.Parallel()
	if LinkWorkflow != "workflow" || LinkAgent != "agent" {
		t.Fatalf("link kinds = %q, %q, want workflow, agent", LinkWorkflow, LinkAgent)
	}
	if ChangeAgentLinked != "agent-linked" || ChangeAgentUnlinked != "agent-unlinked" {
		t.Fatalf("agent link change kinds = %q, %q, want agent-linked, agent-unlinked", ChangeAgentLinked, ChangeAgentUnlinked)
	}
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "unit"})
	recorder := f.sessions.add("engineer-1", project)
	remover := f.sessions.add("architect-a", project)
	loc := time.FixedZone("UTC+8", 8*60*60)
	at := time.Date(2026, 1, 2, 11, 4, 5, 0, loc)

	base := AgentLink{
		Project: project,
		Item:    item,
		Kind:    LinkWorkflow,
		Ref:     "wf_3a9c",
		At:      at,
		By:      recorder,
	}
	row := agentLinkRowFromAgentLink(base)
	if !row.At.Equal(at) || row.At.Location() != time.UTC {
		t.Errorf("stored At = %v, want %v in UTC", row.At, at.UTC())
	}
	if row.RemovedAt != nil || row.RemovedBy != nil {
		t.Errorf("active row removal fields = (%v, %v), want nil", row.RemovedAt, row.RemovedBy)
	}

	var created AgentLink
	var inTx []AgentLink
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return fmt.Errorf("creating agent link: %w", err)
		}
		created = row.agentLink()
		var readErr error
		inTx, readErr = f.svc.AgentLinks(tx, LinkFilter{ID: row.ID})
		return readErr
	})
	if err != nil {
		t.Fatalf("creating and reading agent link: %v", err)
	}
	wantCreated := AgentLink{
		ID:      row.ID,
		Project: project,
		Item:    item,
		Kind:    LinkWorkflow,
		Ref:     "wf_3a9c",
		At:      at.UTC(),
		By:      recorder,
	}
	if created.ID == 0 || !reflect.DeepEqual(created, wantCreated) {
		t.Fatalf("created link = %+v, want %+v", created, wantCreated)
	}
	if created.At.Location() != time.UTC {
		t.Errorf("created At location = %v, want UTC", created.At.Location())
	}
	if !reflect.DeepEqual(inTx, []AgentLink{wantCreated}) {
		t.Errorf("links in caller transaction = %+v, want [%+v]", inTx, wantCreated)
	}

	type nullFlags struct {
		RemovedAtNull int    `gorm:"column:removed_at_null"`
		RemovedByNull int    `gorm:"column:removed_by_null"`
		RemoveReason  string `gorm:"column:remove_reason"`
	}
	readNulls := func(id LinkID) nullFlags {
		t.Helper()
		var flags nullFlags
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Raw(`SELECT removed_at IS NULL AS removed_at_null, removed_by IS NULL AS removed_by_null, remove_reason
				FROM agent_links WHERE id = ?`, id).Scan(&flags).Error
		}); err != nil {
			t.Fatalf("reading null flags for link %d: %v", id, err)
		}
		return flags
	}
	if got, want := readNulls(created.ID), (nullFlags{RemovedAtNull: 1, RemovedByNull: 1}); got != want {
		t.Errorf("active link null flags = %+v, want %+v", got, want)
	}
	all := agentLinksQuery(t, f, LinkFilter{})
	if !reflect.DeepEqual(all, []AgentLink{wantCreated}) {
		t.Fatalf("all links = %+v, want [%+v]", all, wantCreated)
	}
	if !all[0].RemovedAt.IsZero() || all[0].RemovedBy != 0 || all[0].RemoveReason != "" {
		t.Errorf("active link removal fields = %+v, want zero", all[0])
	}

	removedAt := time.Date(2026, 1, 2, 12, 30, 0, 0, loc)
	removed := wantCreated
	removed.RemovedAt = removedAt
	removed.RemovedBy = remover
	removed.RemoveReason = "linked to wrong item"
	removedRow := agentLinkRowFromAgentLink(removed)
	if removedRow.RemovedAt == nil || removedRow.RemovedAt.Location() != time.UTC || !removedRow.RemovedAt.Equal(removedAt) {
		t.Fatalf("stored RemovedAt = %v, want %v in UTC", removedRow.RemovedAt, removedAt.UTC())
	}
	if removedRow.RemovedBy == nil || *removedRow.RemovedBy != remover {
		t.Fatalf("stored RemovedBy = %v, want %d", removedRow.RemovedBy, remover)
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Exec(`UPDATE agent_links SET removed_at = ?, removed_by = ?, remove_reason = ? WHERE id = ?`,
			*removedRow.RemovedAt, *removedRow.RemovedBy, removedRow.RemoveReason, removedRow.ID).Error
	}); err != nil {
		t.Fatalf("removing agent link: %v", err)
	}
	wantRemoved := removed
	wantRemoved.RemovedAt = removedAt.UTC()
	gotRemoved := agentLinksQuery(t, f, LinkFilter{ID: created.ID})
	if len(gotRemoved) != 1 || !reflect.DeepEqual(gotRemoved[0], wantRemoved) {
		t.Fatalf("removed link = %+v, want %+v", gotRemoved, wantRemoved)
	}
	if gotRemoved[0].RemovedAt.Location() != time.UTC {
		t.Errorf("removed RemovedAt location = %v, want UTC", gotRemoved[0].RemovedAt.Location())
	}
	if got, want := readNulls(created.ID), (nullFlags{RemoveReason: "linked to wrong item"}); got != want {
		t.Errorf("removed link null flags = %+v, want %+v", got, want)
	}

	directRow := agentLinkRow{
		ID: 99, ProjectID: project, ItemID: item, Kind: LinkAgent, Ref: "a7f20e",
		At: at, By: recorder, RemovedAt: &removedAt, RemovedBy: &remover, RemoveReason: "why",
	}
	direct := directRow.agentLink()
	if direct.At.Location() != time.UTC || direct.RemovedAt.Location() != time.UTC ||
		!direct.At.Equal(at) || !direct.RemovedAt.Equal(removedAt) ||
		direct.RemovedBy != remover || direct.RemoveReason != "why" {
		t.Errorf("row conversion = %+v, want UTC times and removal fields", direct)
	}
	if round := agentLinkRowFromAgentLink(direct); round.RemovedAt == nil || round.RemovedBy == nil ||
		round.At.Location() != time.UTC || round.RemovedAt.Location() != time.UTC {
		t.Errorf("converted row = %+v, want UTC times and removal pointers", round)
	}
}

// TestAgentLinksFiltersOrderAndEmpty checks every filter, combinations, ID
// ordering, and non-nil empty results.
func TestAgentLinksFiltersOrderAndEmpty(t *testing.T) {
	t.Parallel()

	emptyFixture := newFixture(t)
	empty := agentLinksQuery(t, emptyFixture, LinkFilter{})
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty links = %#v, want a non-nil empty slice", empty)
	}
	noMatch := agentLinksQuery(t, emptyFixture, LinkFilter{Project: 1, Kind: LinkWorkflow, Ref: "wf_none", Active: true})
	if noMatch == nil || len(noMatch) != 0 {
		t.Fatalf("unmatched links = %#v, want a non-nil empty slice", noMatch)
	}

	f := newFixture(t)
	p1 := f.external.addProject("example/app")
	p2 := f.external.addProject("example/other")
	itemA := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "A"})
	itemB := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "B"})
	itemD := queryAddItem(t, f, itemRow{ProjectID: p2, Kind: KindUnit, Title: "D"})
	s1 := f.sessions.add("engineer-1", p1)
	s2 := f.sessions.add("architect-a", p2)
	base := f.clock.Now()

	add := func(id LinkID, project external.ProjectID, item ItemID, kind, ref string, at time.Time, by session.SessionID, removedAt time.Time, removedBy session.SessionID, reason string) {
		t.Helper()
		link := AgentLink{
			ID: id, Project: project, Item: item, Kind: kind, Ref: ref, At: at, By: by,
			RemovedAt: removedAt, RemovedBy: removedBy, RemoveReason: reason,
		}
		got := agentLinksInsert(t, f, link)
		if got.ID != id {
			t.Fatalf("inserted link ID = %d, want %d", got.ID, id)
		}
	}
	add(10, p1, itemA, LinkWorkflow, "wf_1", base.Add(10*time.Minute), s1, time.Time{}, 0, "")
	add(20, p1, itemB, LinkAgent, "a1", base.Add(20*time.Minute), s1, base.Add(25*time.Minute), s1, "linked to wrong item")
	add(5, p1, itemA, LinkAgent, "a2", base.Add(5*time.Minute), s2, time.Time{}, 0, "")
	add(25, p2, itemD, LinkWorkflow, "wf_2", base.Add(25*time.Minute), s1, time.Time{}, 0, "")
	add(30, p1, itemA, LinkWorkflow, "wf_3", base.Add(30*time.Minute), s2, base.Add(35*time.Minute), s2, "duplicate")
	add(40, p2, itemD, LinkAgent, "a1", base.Add(40*time.Minute), s1, time.Time{}, 0, "")

	wantByID := map[LinkID]AgentLink{
		5: {
			ID: 5, Project: p1, Item: itemA, Kind: LinkAgent, Ref: "a2",
			At: base.Add(5 * time.Minute).UTC(), By: s2,
		},
		10: {
			ID: 10, Project: p1, Item: itemA, Kind: LinkWorkflow, Ref: "wf_1",
			At: base.Add(10 * time.Minute).UTC(), By: s1,
		},
		20: {
			ID: 20, Project: p1, Item: itemB, Kind: LinkAgent, Ref: "a1",
			At: base.Add(20 * time.Minute).UTC(), By: s1,
			RemovedAt: base.Add(25 * time.Minute).UTC(), RemovedBy: s1,
			RemoveReason: "linked to wrong item",
		},
		25: {
			ID: 25, Project: p2, Item: itemD, Kind: LinkWorkflow, Ref: "wf_2",
			At: base.Add(25 * time.Minute).UTC(), By: s1,
		},
		30: {
			ID: 30, Project: p1, Item: itemA, Kind: LinkWorkflow, Ref: "wf_3",
			At: base.Add(30 * time.Minute).UTC(), By: s2,
			RemovedAt: base.Add(35 * time.Minute).UTC(), RemovedBy: s2,
			RemoveReason: "duplicate",
		},
		40: {
			ID: 40, Project: p2, Item: itemD, Kind: LinkAgent, Ref: "a1",
			At: base.Add(40 * time.Minute).UTC(), By: s1,
		},
	}
	wantAll := []AgentLink{
		wantByID[5], wantByID[10], wantByID[20], wantByID[25], wantByID[30], wantByID[40],
	}
	if got := agentLinksQuery(t, f, LinkFilter{}); !reflect.DeepEqual(got, wantAll) {
		t.Fatalf("all links = %+v, want %+v", got, wantAll)
	}

	cases := []struct {
		name   string
		filter LinkFilter
		want   []LinkID
	}{
		{"all", LinkFilter{}, []LinkID{5, 10, 20, 25, 30, 40}},
		{"project p1", LinkFilter{Project: p1}, []LinkID{5, 10, 20, 30}},
		{"project p2", LinkFilter{Project: p2}, []LinkID{25, 40}},
		{"item A", LinkFilter{Items: []ItemID{itemA}}, []LinkID{5, 10, 30}},
		{"item B", LinkFilter{Items: []ItemID{itemB}}, []LinkID{20}},
		{"multiple items", LinkFilter{Items: []ItemID{itemA, itemB}}, []LinkID{5, 10, 20, 30}},
		{"duplicate item", LinkFilter{Items: []ItemID{itemA, itemA}}, []LinkID{5, 10, 30}},
		{"multiple and duplicate items", LinkFilter{Items: []ItemID{itemB, itemA, itemB}}, []LinkID{5, 10, 20, 30}},
		{"kind workflow", LinkFilter{Kind: LinkWorkflow}, []LinkID{10, 25, 30}},
		{"kind agent", LinkFilter{Kind: LinkAgent}, []LinkID{5, 20, 40}},
		{"ref a1", LinkFilter{Ref: "a1"}, []LinkID{20, 40}},
		{"ref wf_3", LinkFilter{Ref: "wf_3"}, []LinkID{30}},
		{"id 25", LinkFilter{ID: 25}, []LinkID{25}},
		{"unknown id", LinkFilter{ID: 999}, []LinkID{}},
		{"active", LinkFilter{Active: true}, []LinkID{5, 10, 25, 40}},
		{"active project p1", LinkFilter{Project: p1, Active: true}, []LinkID{5, 10}},
		{"active project p1 workflow", LinkFilter{Project: p1, Kind: LinkWorkflow, Active: true}, []LinkID{10}},
		{"active removed id", LinkFilter{ID: 20, Active: true}, []LinkID{}},
		{"project p2 item D active agent a1", LinkFilter{Project: p2, Items: []ItemID{itemD}, Kind: LinkAgent, Ref: "a1", Active: true}, []LinkID{40}},
		{"project p1 items workflow active", LinkFilter{Project: p1, Items: []ItemID{itemA, itemB}, Kind: LinkWorkflow, Active: true}, []LinkID{10}},
		{"id and project mismatch", LinkFilter{ID: 25, Project: p1}, []LinkID{}},
		{"no match", LinkFilter{Project: p2, Kind: LinkAgent, Ref: "wf_1"}, []LinkID{}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := agentLinksQuery(t, f, tc.filter)
			if got == nil {
				t.Fatal("links are nil, want a non-nil slice")
			}
			gotIDs := agentLinksIDs(got)
			if len(gotIDs) != len(tc.want) || (len(tc.want) > 0 && !reflect.DeepEqual(gotIDs, tc.want)) {
				t.Fatalf("link IDs = %v, want %v", gotIDs, tc.want)
			}
		})
	}

	removedLinks := agentLinksQuery(t, f, LinkFilter{ID: 20})
	if len(removedLinks) != 1 || !reflect.DeepEqual(removedLinks[0], wantByID[20]) {
		t.Fatalf("removed link = %+v, want %+v", removedLinks, wantByID[20])
	}
	if removedLinks[0].RemovedAt.IsZero() || removedLinks[0].RemovedBy != s1 ||
		removedLinks[0].RemoveReason != "linked to wrong item" {
		t.Errorf("removed link fields = %+v, want removal time, remover and reason", removedLinks[0])
	}
	for _, link := range agentLinksQuery(t, f, LinkFilter{Active: true}) {
		if !link.RemovedAt.IsZero() || link.RemovedBy != 0 || link.RemoveReason != "" {
			t.Errorf("active link %d has removal fields: %+v", link.ID, link)
		}
	}
}

// TestAgentLinksSingleQuery checks AgentLinks queries agent_links once.
func TestAgentLinksSingleQuery(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "unit"})
	by := f.sessions.add("engineer-1", project)
	agentLinksInsert(t, f, AgentLink{
		Project: project, Item: item, Kind: LinkAgent, Ref: "a7f20e", At: f.clock.Now(), By: by,
	})

	var queries int
	const name = "ledger-test-count-agent-links"
	if err := f.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "agent_links" {
			queries++
		}
	}); err != nil {
		t.Fatalf("registering agent_links query counter: %v", err)
	}
	t.Cleanup(func() {
		if err := f.db.Callback().Query().Remove(name); err != nil {
			t.Errorf("removing agent_links query counter: %v", err)
		}
	})

	links := agentLinksQuery(t, f, LinkFilter{Project: project, Active: true})
	if len(links) != 1 {
		t.Fatalf("links = %+v, want one", links)
	}
	if queries != 1 {
		t.Fatalf("agent_links queries = %d, want 1", queries)
	}
}

// TestAgentLinksQueryFailure checks a query failure is returned as an error.
func TestAgentLinksQueryFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const name = "ledger-test-fail-agent-links-read"
	if err := f.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "agent_links" {
			tx.AddError(errors.New("injected agent links read failure"))
		}
	}); err != nil {
		t.Fatalf("registering agent_links read failure: %v", err)
	}
	t.Cleanup(func() {
		if err := f.db.Callback().Query().Remove(name); err != nil {
			t.Errorf("removing agent_links read failure: %v", err)
		}
	})
	var links []AgentLink
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var readErr error
		links, readErr = f.svc.AgentLinks(tx, LinkFilter{})
		return readErr
	})
	if err == nil || !strings.Contains(err.Error(), "injected agent links read failure") {
		t.Fatalf("AgentLinks error = %v, want injected agent links read failure", err)
	}
	if links != nil {
		t.Errorf("AgentLinks on failure = %#v, want nil", links)
	}
}
