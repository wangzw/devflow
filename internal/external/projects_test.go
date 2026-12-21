package external

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

// TestProjectsFind checks case-insensitive lookup, GitHub casing in results,
// malformed names and the sorted list of registered projects in errors.
func TestProjectsFind(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	projects := map[string]Project{}
	for i, name := range []string{"zeta/one", "Alpha/two", "beta/three"} {
		at := testModuleNow.Add(time.Duration(i) * time.Hour)
		p := Project{
			Name:         name,
			Target:       "main",
			Baseline:     "baseline-" + name,
			Clone:        "/clones/" + name,
			RegisteredAt: at,
		}
		p.ID = insertTestProject(t, m.db, p, int64(10+i), p.Clone)
		projects[name] = p
	}

	for _, query := range []string{"Alpha/two", "alpha/two", "ALPHA/TWO", "aLpHa/tWo"} {
		got, err := m.Find(m.db, query)
		if err != nil {
			t.Fatalf("Find(%q): %v", query, err)
		}
		if !reflect.DeepEqual(got, projects["Alpha/two"]) {
			t.Errorf("Find(%q) = %+v, want %+v", query, got, projects["Alpha/two"])
		}
	}

	wantDetail := "registered projects: Alpha/two, beta/three, zeta/one"
	for _, query := range []string{
		"app",
		"a/b/c",
		"",
		"/repo",
		"owner/",
		"a//b",
		"other/repo",
	} {
		_, err := m.Find(m.db, query)
		code, ok := apperr.CodeOf(err)
		if !ok || code != apperr.UnknownProject {
			t.Errorf("Find(%q) code = %q, %v; want unknown-project", query, code, ok)
			continue
		}
		var appErr *apperr.Error
		if !errors.As(err, &appErr) {
			t.Errorf("Find(%q) error %v is not *apperr.Error", query, err)
			continue
		}
		if appErr.Detail != wantDetail {
			t.Errorf("Find(%q) detail = %q, want %q", query, appErr.Detail, wantDetail)
		}
	}
}

// TestProjectsFindLegacyName checks that a name kept by a project after a name
// conflict, owner/repo@id, is found regardless of case and that malformed
// suffixes are rejected.
func TestProjectsFindLegacyName(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	p := Project{
		Name:         "Example/App@41",
		Target:       "main",
		Baseline:     "base",
		Clone:        "/clones/Example/App",
		RegisteredAt: testModuleNow,
	}
	p.ID = insertTestProject(t, m.db, p, 41, p.Clone)

	for _, query := range []string{"Example/App@41", "example/app@41", "EXAMPLE/APP@41", "eXaMpLe/ApP@41"} {
		got, err := m.Find(m.db, query)
		if err != nil {
			t.Fatalf("Find(%q): %v", query, err)
		}
		if !reflect.DeepEqual(got, p) {
			t.Errorf("Find(%q) = %+v, want %+v", query, got, p)
		}
	}

	wantDetail := "registered projects: Example/App@41"
	for _, query := range []string{
		"Example/App@",
		"Example/App@x",
		"Example/App@41x",
		"Example/App@@41",
		"Example/App@1/2",
		"Example/@41",
		"ow@ner/App@41",
	} {
		_, err := m.Find(m.db, query)
		code, ok := apperr.CodeOf(err)
		if !ok || code != apperr.UnknownProject {
			t.Errorf("Find(%q) code = %q, %v; want unknown-project", query, code, ok)
			continue
		}
		var appErr *apperr.Error
		if !errors.As(err, &appErr) {
			t.Errorf("Find(%q) error %v is not *apperr.Error", query, err)
			continue
		}
		if appErr.Detail != wantDetail {
			t.Errorf("Find(%q) detail = %q, want %q", query, appErr.Detail, wantDetail)
		}
	}
}

// TestValidProjectNameAndLookup checks the canonical project segment, name and
// legacy lookup suffix rules.
func TestValidProjectNameAndLookup(t *testing.T) {
	t.Parallel()

	segmentCases := []struct {
		segment string
		want    bool
	}{
		{"a", true},
		{"...", true},
		{".hidden", true},
		{"my-repo_1.v2", true},
		{"", false},
		{".", false},
		{"..", false},
		{"a/b", false},
		{"a b", false},
		{"a@b", false},
	}
	for _, tc := range segmentCases {
		if got := ValidProjectSegment(tc.segment); got != tc.want {
			t.Errorf("ValidProjectSegment(%q) = %v, want %v", tc.segment, got, tc.want)
		}
	}

	nameCases := []struct {
		name string
		want bool
	}{
		{"owner/repo", true},
		{"A/B", true},
		{"my-org/my_repo.v2", true},
		{".hidden/repo", true},
		{"owner/...", true},
		{"acme", false},
		{"/repo", false},
		{"owner/", false},
		{"owner/repo/extra", false},
		{"owner/repo@41", false},
		{"./repo", false},
		{"owner/.", false},
		{"owner/..", false},
		{"owner//repo", false},
		{"owner/re po", false},
		{"owner/repo!", false},
	}
	for _, tc := range nameCases {
		if got := ValidProjectName(tc.name); got != tc.want {
			t.Errorf("ValidProjectName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}

	lookupCases := []struct {
		name string
		want bool
	}{
		{"owner/repo", true},
		{"owner/repo@41", true},
		{"owner/repo@0", true},
		{"owner/repo@007", true},
		{"owner/repo@", false},
		{"@x", false},
		{"owner/repo@1x", false},
		{"owner/repo@@41", false},
		{"owner/repo@1/2", false},
		{"Example/@41", false},
		{"ow@ner/App@41", false},
		{"", false},
		{"./repo", false},
		{"owner/..", false},
		{"owner/.@41", false},
		{"owner/..@41", false},
		{"./.@41", false},
	}
	for _, tc := range lookupCases {
		if got := ValidProjectLookupName(tc.name); got != tc.want {
			t.Errorf("ValidProjectLookupName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestProjectsFindEmpty checks the error detail when no project is registered.
func TestProjectsFindEmpty(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	for _, query := range []string{"app", "owner/repo"} {
		_, err := m.Find(m.db, query)
		code, ok := apperr.CodeOf(err)
		if !ok || code != apperr.UnknownProject {
			t.Errorf("Find(%q) code = %q, %v; want unknown-project", query, code, ok)
			continue
		}
		var appErr *apperr.Error
		if !errors.As(err, &appErr) {
			t.Errorf("Find(%q) error %v is not *apperr.Error", query, err)
			continue
		}
		if appErr.Detail != "no projects are registered" {
			t.Errorf("Find(%q) detail = %q, want %q", query, appErr.Detail, "no projects are registered")
		}
	}
}

// TestProjectsList checks that List returns every project sorted by name
// without regard to case and returns an empty slice for an empty database.
func TestProjectsList(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	empty, err := m.List(m.db)
	if err != nil {
		t.Fatalf("List on empty database: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("List on empty database = %#v, want non-nil empty slice", empty)
	}

	want := make([]Project, 0, 3)
	for i, name := range []string{"Beta/x", "alpha/y", "gamma/z"} {
		p := Project{
			Name:         name,
			Target:       "main",
			Baseline:     "base-" + name,
			Clone:        "/clones/" + name,
			RegisteredAt: testModuleNow.Add(time.Duration(i) * time.Minute),
		}
		p.ID = insertTestProject(t, m.db, p, int64(20+i), p.Clone)
		want = append(want, p)
	}
	want[0], want[1] = want[1], want[0]

	got, err := m.List(m.db)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("List = %+v, want %+v", got, want)
	}
}

// TestProjectsGet checks lookup by id and the unknown-project error for a
// missing id.
func TestProjectsGet(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	want := Project{
		Name:         "Example/App",
		Target:       "develop",
		Baseline:     "abc123",
		Clone:        "/clones/Example/App",
		RegisteredAt: testModuleNow,
	}
	want.ID = insertTestProject(t, m.db, want, 77, want.Clone)

	got, err := m.Get(m.db, want.ID)
	if err != nil {
		t.Fatalf("Get(%d): %v", want.ID, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Get(%d) = %+v, want %+v", want.ID, got, want)
	}

	_, err = m.Get(m.db, want.ID+1)
	code, ok := apperr.CodeOf(err)
	if !ok || code != apperr.UnknownProject {
		t.Fatalf("Get(missing) code = %q, %v; want unknown-project", code, ok)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("Get(missing) error %v is not *apperr.Error", err)
	}
	if appErr.Detail != "registered projects: Example/App" {
		t.Errorf("Get(missing) detail = %q, want %q", appErr.Detail, "registered projects: Example/App")
	}
}

// TestProjectsCloneField checks that project reads return the registered clone
// and that taking the clone for another project clears it.
func TestProjectsCloneField(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	first := Project{Name: "Example/First", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}
	first.ID = insertTestProject(t, m.db, first, 101, "/clones/first")
	first.Clone = "/clones/first"
	second := Project{Name: "Example/Second", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}
	second.ID = insertTestProject(t, m.db, second, 102, "/clones/second")
	second.Clone = "/clones/second"
	uncloned := Project{Name: "Example/Uncloned", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}
	uncloned.ID = insertTestProject(t, m.db, uncloned, 103, "")

	if got, err := m.Get(m.db, first.ID); err != nil || !reflect.DeepEqual(got, first) {
		t.Errorf("Get(first) = %+v, %v; want %+v", got, err, first)
	}
	if got, err := m.Find(m.db, "example/first"); err != nil || got.Clone != first.Clone {
		t.Errorf("Find(first).Clone = %q, %v; want %q", got.Clone, err, first.Clone)
	}
	if got, err := m.Get(m.db, uncloned.ID); err != nil || got.Clone != "" {
		t.Errorf("Get(uncloned).Clone = %q, %v; want empty", got.Clone, err)
	}

	if err := m.AddClone(m.db, second.ID, first.Clone); err != nil {
		t.Fatalf("AddClone taking first clone: %v", err)
	}
	gotFirst, err := m.Get(m.db, first.ID)
	if err != nil {
		t.Fatalf("Get(first) after takeover: %v", err)
	}
	if gotFirst.Clone != "" {
		t.Errorf("Get(first).Clone after takeover = %q, want empty", gotFirst.Clone)
	}
	gotSecond, err := m.Get(m.db, second.ID)
	if err != nil {
		t.Fatalf("Get(second) after takeover: %v", err)
	}
	if gotSecond.Clone != second.Clone {
		t.Errorf("Get(second).Clone after takeover = %q, want %q", gotSecond.Clone, second.Clone)
	}
	projects, err := m.List(m.db)
	if err != nil {
		t.Fatalf("List after takeover: %v", err)
	}
	byID := make(map[ProjectID]Project, len(projects))
	for _, p := range projects {
		byID[p.ID] = p
	}
	if byID[first.ID].Clone != "" || byID[second.ID].Clone != second.Clone || byID[uncloned.ID].Clone != "" {
		t.Errorf("List clones = first %q, second %q, uncloned %q; want empty, %q, empty",
			byID[first.ID].Clone, byID[second.ID].Clone, byID[uncloned.ID].Clone, second.Clone)
	}
}

// TestClonesAddClone checks idempotent session clones, preservation of
// user-registered markers, raw path storage and the missing-project error.
func TestClonesAddClone(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	project := Project{Name: "Example/App", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}
	project.ID = insertTestProject(t, m.db, project, 88, "/registered/repo")
	insertTestClone(t, m.db, project.ID, "/registered/repo", true)

	registered, all, err := m.clonesOf(m.db, project.ID)
	if err != nil {
		t.Fatalf("clonesOf initial: %v", err)
	}
	if registered != "/registered/repo" {
		t.Errorf("registered = %q, want %q", registered, "/registered/repo")
	}
	want := []cloneRow{{Path: "/registered/repo", ByUser: true}}
	if !reflect.DeepEqual(all, want) {
		t.Errorf("clones initial = %+v, want %+v", all, want)
	}

	if err = m.AddClone(m.db, project.ID, "/session/repo"); err != nil {
		t.Fatalf("AddClone session: %v", err)
	}
	want = []cloneRow{
		{Path: "/registered/repo", ByUser: true},
		{Path: "/session/repo", ByUser: false},
	}
	if _, all, err = m.clonesOf(m.db, project.ID); err != nil || !reflect.DeepEqual(all, want) {
		t.Errorf("clones after session AddClone = %+v, %v; want %+v", all, err, want)
	}

	if err = m.AddClone(m.db, project.ID, "/session/repo"); err != nil {
		t.Fatalf("repeat AddClone session: %v", err)
	}
	if _, all, err = m.clonesOf(m.db, project.ID); err != nil || !reflect.DeepEqual(all, want) {
		t.Errorf("clones after repeated AddClone = %+v, %v; want %+v", all, err, want)
	}

	if err = m.AddClone(m.db, project.ID, "/registered/repo"); err != nil {
		t.Fatalf("AddClone registered path: %v", err)
	}
	if registered, all, err = m.clonesOf(m.db, project.ID); err != nil || registered != "/registered/repo" || !reflect.DeepEqual(all, want) {
		t.Errorf("clones after AddClone of registered path = %q, %+v, %v; want %q, %+v", registered, all, err, "/registered/repo", want)
	}

	raw := "/tmp/./a/../raw-path/"
	if err = m.AddClone(m.db, project.ID, raw); err != nil {
		t.Fatalf("AddClone raw path: %v", err)
	}
	_, all, err = m.clonesOf(m.db, project.ID)
	if err != nil {
		t.Fatalf("clonesOf after raw path: %v", err)
	}
	wantRaw := []cloneRow{
		{Path: "/registered/repo", ByUser: true},
		{Path: "/session/repo", ByUser: false},
		{Path: raw, ByUser: false},
	}
	if !reflect.DeepEqual(all, wantRaw) {
		t.Errorf("clones after raw AddClone = %+v, want %+v", all, wantRaw)
	}

	err = m.AddClone(m.db, 9999, "/missing/repo")
	code, ok := apperr.CodeOf(err)
	if !ok || code != apperr.UnknownProject {
		t.Fatalf("AddClone(missing) code = %q, %v; want unknown-project", code, ok)
	}
	if _, after, err := m.clonesOf(m.db, project.ID); err != nil || !reflect.DeepEqual(after, wantRaw) {
		t.Errorf("clones changed after failed AddClone = %+v, %v; want %+v", after, err, wantRaw)
	}
}

// TestClonesAddCloneOwnership checks that AddClone removes a path from another
// project and clears that project's registered clone when it was that path.
func TestClonesAddCloneOwnership(t *testing.T) {
	t.Parallel()

	m := newTestModule(t)
	first := Project{Name: "Example/First", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}
	first.ID = insertTestProject(t, m.db, first, 92, "/shared")
	insertTestClone(t, m.db, first.ID, "/shared", true)
	insertTestClone(t, m.db, first.ID, "/first/session", false)
	second := Project{Name: "Example/Second", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}
	second.ID = insertTestProject(t, m.db, second, 93, "/second")
	insertTestClone(t, m.db, second.ID, "/second", true)

	if err := m.AddClone(m.db, second.ID, "/shared"); err != nil {
		t.Fatalf("AddClone shared path: %v", err)
	}

	registered, all, err := m.clonesOf(m.db, first.ID)
	if err != nil {
		t.Fatalf("clonesOf(first): %v", err)
	}
	if registered != "" {
		t.Errorf("first registered clone = %q, want empty", registered)
	}
	wantFirst := []cloneRow{{Path: "/first/session", ByUser: false}}
	if !reflect.DeepEqual(all, wantFirst) {
		t.Errorf("first clones = %+v, want %+v", all, wantFirst)
	}

	registered, all, err = m.clonesOf(m.db, second.ID)
	if err != nil {
		t.Fatalf("clonesOf(second): %v", err)
	}
	if registered != "/second" {
		t.Errorf("second registered clone = %q, want /second", registered)
	}
	wantSecond := []cloneRow{
		{Path: "/second", ByUser: true},
		{Path: "/shared", ByUser: false},
	}
	if !reflect.DeepEqual(all, wantSecond) {
		t.Errorf("second clones = %+v, want %+v", all, wantSecond)
	}
}

// TestClonesOf checks sorted clones, registered clone marking, the missing
// project error and inclusion of the registered clone when no row exists.
func TestClonesOf(t *testing.T) {
	t.Parallel()

	t.Run("sorted with markers", func(t *testing.T) {
		t.Parallel()
		m := newTestModule(t)
		project := Project{Name: "Example/App", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}
		project.ID = insertTestProject(t, m.db, project, 90, "/m")
		insertTestClone(t, m.db, project.ID, "/z", false)
		insertTestClone(t, m.db, project.ID, "/m", true)
		insertTestClone(t, m.db, project.ID, "/a", false)

		registered, all, err := m.clonesOf(m.db, project.ID)
		if err != nil {
			t.Fatalf("clonesOf: %v", err)
		}
		if registered != "/m" {
			t.Errorf("registered = %q, want %q", registered, "/m")
		}
		want := []cloneRow{
			{Path: "/a", ByUser: false},
			{Path: "/m", ByUser: true},
			{Path: "/z", ByUser: false},
		}
		if !reflect.DeepEqual(all, want) {
			t.Errorf("clonesOf all = %+v, want %+v", all, want)
		}
	})

	t.Run("registered clone without row", func(t *testing.T) {
		t.Parallel()
		m := newTestModule(t)
		project := Project{Name: "Example/App", Target: "main", Baseline: "base", RegisteredAt: testModuleNow}
		project.ID = insertTestProject(t, m.db, project, 91, "/only")

		registered, all, err := m.clonesOf(m.db, project.ID)
		if err != nil {
			t.Fatalf("clonesOf: %v", err)
		}
		if registered != "/only" {
			t.Errorf("registered = %q, want %q", registered, "/only")
		}
		want := []cloneRow{{Path: "/only", ByUser: true}}
		if !reflect.DeepEqual(all, want) {
			t.Errorf("clonesOf all = %+v, want %+v", all, want)
		}
	})

	t.Run("missing project", func(t *testing.T) {
		t.Parallel()
		m := newTestModule(t)
		_, _, err := m.clonesOf(m.db, 12345)
		code, ok := apperr.CodeOf(err)
		if !ok || code != apperr.UnknownProject {
			t.Fatalf("clonesOf(missing) code = %q, %v; want unknown-project", code, ok)
		}
	})
}

func insertTestProject(t *testing.T, db *gorm.DB, p Project, repoID int64, clone string) ProjectID {
	t.Helper()
	at := p.RegisteredAt
	if at.IsZero() {
		at = testModuleNow
	}
	if err := db.Exec(
		`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
		repoID, p.Name, p.Target, p.Baseline, clone, at.UTC(),
	).Error; err != nil {
		t.Fatalf("insert project %q: %v", p.Name, err)
	}
	var id ProjectID
	if err := db.Raw(`SELECT id FROM projects WHERE repo_id = ?`, repoID).Row().Scan(&id); err != nil {
		t.Fatalf("read project %q id: %v", p.Name, err)
	}
	return id
}

func insertTestClone(t *testing.T, db *gorm.DB, id ProjectID, path string, byUser bool) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO clones (project_id, path, registered_by_user) VALUES (?, ?, ?)`,
		id, path, byUser,
	).Error; err != nil {
		t.Fatalf("insert clone %q: %v", path, err)
	}
}
