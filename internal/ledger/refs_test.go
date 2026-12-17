package ledger

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type refModel struct {
	*fixture
	projectA external.ProjectID
	projectB external.ProjectID
	owner    session.SessionID
	unitA    ItemID
	workA    ItemID
	taskB    ItemID
	at       time.Time
}

func newRefModel(t *testing.T) *refModel {
	t.Helper()
	f := newFixture(t)
	a := f.external.addProject("example/app")
	b := f.external.addProject("other/lib")
	owner := f.sessions.add("architect", a)
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		p, ok := f.external.projectByName(name)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
		}
		return p, nil
	}
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		p, ok := f.external.projectByID(id)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
		}
		return p, nil
	}

	issue41 := 41
	unitA := insertRefItem(t, f, itemRow{
		ProjectID: a,
		Kind:      KindUnit,
		Title:     "unit with issue",
		Issue:     &issue41,
		Owner:     &owner,
	})
	parent := unitA
	workA := insertRefItem(t, f, itemRow{
		ProjectID: a,
		Kind:      KindWorkItem,
		Parent:    &parent,
		Title:     "work item",
	})
	issue9 := 9
	taskB := insertRefItem(t, f, itemRow{
		ProjectID: b,
		Kind:      KindTask,
		Title:     "task in other project",
		Issue:     &issue9,
	})
	return &refModel{
		fixture:  f,
		projectA: a,
		projectB: b,
		owner:    owner,
		unitA:    unitA,
		workA:    workA,
		taskB:    taskB,
		at:       f.clock.Now(),
	}
}

func insertRefItem(t *testing.T, f *fixture, row itemRow, extra ...eventRow) ItemID {
	t.Helper()
	events := make([]eventRow, 0, 1+len(extra))
	events = append(events, eventRow{Event: EventCreated, At: f.clock.Now()})
	events = append(events, extra...)
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		for i := range events {
			events[i].ItemID = row.ID
			if events[i].Position == 0 {
				events[i].Position = i + 1
			}
			if events[i].At.IsZero() {
				events[i].At = f.clock.Now()
			}
			if err := tx.Create(&events[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("creating item %q: %v", row.Title, err)
	}
	return row.ID
}

func resolveRef(t *testing.T, f *fixture, ctx context.Context, ref, project string) (Item, error) {
	t.Helper()
	var item Item
	err := dbtx.Read(ctx, f.db, func(tx *gorm.DB) error {
		var err error
		item, err = f.svc.ResolveItem(ctx, tx, ref, project)
		return err
	})
	return item, err
}

func requireRefError(t *testing.T, err error, want apperr.Code) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("ResolveItem returned nil error, want %s", want)
	}
	code, ok := apperr.CodeOf(err)
	if !ok || code != want {
		t.Fatalf("ResolveItem error code = %q, err = %v, want %q", code, err, want)
	}
	var coded *apperr.Error
	if !errors.As(err, &coded) {
		t.Fatalf("ResolveItem error %v is not *apperr.Error", err)
	}
	return coded
}

func checkRefItem(t *testing.T, m *refModel, got Item, wantID ItemID) {
	t.Helper()
	if got.ID != wantID {
		t.Fatalf("ResolveItem returned item %d, want %d", got.ID, wantID)
	}
	if got.Status != EventCreated {
		t.Errorf("Status = %q, want %q", got.Status, EventCreated)
	}
	switch wantID {
	case m.unitA:
		if got.Project != m.projectA || got.Kind != KindUnit || got.Title != "unit with issue" ||
			got.Issue != 41 || got.Parent != 0 || got.Owner != m.owner || got.Assignee != 0 {
			t.Errorf("unit item = %+v", got)
		}
	case m.workA:
		if got.Project != m.projectA || got.Kind != KindWorkItem || got.Title != "work item" ||
			got.Issue != 0 || got.Parent != m.unitA || got.Owner != m.owner || got.Assignee != 0 {
			t.Errorf("work item = %+v", got)
		}
	case m.taskB:
		if got.Project != m.projectB || got.Kind != KindTask || got.Title != "task in other project" ||
			got.Issue != 9 || got.Parent != 0 || got.Owner != 0 || got.Assignee != 0 {
			t.Errorf("task item = %+v", got)
		}
	default:
		t.Fatalf("checkRefItem: unexpected item %d", wantID)
	}
}

// TestRefResolveForms checks item ID, #issue, and project#issue references and their errors.
func TestRefResolveForms(t *testing.T) {
	t.Parallel()
	m := newRefModel(t)

	cases := []struct {
		name    string
		ref     string
		project string
		session string
		wantID  ItemID
		wantErr apperr.Code
	}{
		{name: "id", ref: strconv.Itoa(int(m.unitA)), wantID: m.unitA},
		{name: "id work item", ref: strconv.Itoa(int(m.workA)), wantID: m.workA},
		{name: "id other project", ref: strconv.Itoa(int(m.taskB)), wantID: m.taskB},
		{name: "id with matching project", ref: strconv.Itoa(int(m.unitA)), project: "example/app", wantID: m.unitA},
		{name: "id with mismatched project", ref: strconv.Itoa(int(m.unitA)), project: "other/lib", wantErr: apperr.InvalidArgument},
		{name: "id missing", ref: "99999", wantErr: apperr.NotFound},
		{name: "id zero", ref: "0", wantErr: apperr.NotFound},
		{name: "issue with project", ref: "#41", project: "example/app", wantID: m.unitA},
		{name: "issue with default project", ref: "#41", session: "architect", wantID: m.unitA},
		{name: "issue in another project", ref: "#9", project: "other/lib", wantID: m.taskB},
		{name: "issue missing in project", ref: "#77", project: "example/app", wantErr: apperr.NotRecorded},
		{name: "issue missing in default project", ref: "#77", session: "architect", wantErr: apperr.NotRecorded},
		{name: "issue zero", ref: "#0", project: "example/app", wantErr: apperr.NotRecorded},
		{name: "issue unknown project", ref: "#41", project: "missing/repo", wantErr: apperr.UnknownProject},
		{name: "issue belongs to another project", ref: "#9", project: "example/app", wantErr: apperr.NotRecorded},
		{name: "full name", ref: "example/app#41", wantID: m.unitA},
		{name: "full name ignores default project", ref: "other/lib#9", session: "architect", wantID: m.taskB},
		{name: "full name case-insensitive", ref: "EXAMPLE/APP#41", wantID: m.unitA},
		{name: "full name missing issue", ref: "example/app#77", wantErr: apperr.NotRecorded},
		{name: "full name unknown project", ref: "missing/repo#41", wantErr: apperr.UnknownProject},
		{name: "full name with mismatched project", ref: "example/app#41", project: "other/lib", wantErr: apperr.InvalidArgument},
		{name: "full name with matching project", ref: "example/app#41", project: "EXAMPLE/APP", wantID: m.unitA},
		{name: "project checked before malformed ref", ref: "not-a-ref", project: "missing/repo", wantErr: apperr.UnknownProject},
		{name: "malformed number with valid project", ref: "#abc", project: "example/app", wantErr: apperr.InvalidArgument},
		{name: "malformed number with unknown project", ref: "#abc", project: "missing/repo", wantErr: apperr.UnknownProject},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.session != "" {
				ctx = withSession(ctx, tc.session)
			}
			item, err := resolveRef(t, m.fixture, ctx, tc.ref, tc.project)
			if tc.wantErr != "" {
				requireRefError(t, err, tc.wantErr)
				if item.ID != 0 {
					t.Errorf("failed resolve returned item %+v", item)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveItem(%q, %q) error: %v", tc.ref, tc.project, err)
			}
			checkRefItem(t, m, item, tc.wantID)
		})
	}
}

// TestRefFullNameCallsExternalFind checks a full-name reference looks up the project through external.Find.
func TestRefFullNameCallsExternalFind(t *testing.T) {
	t.Parallel()
	m := newRefModel(t)
	var names []string
	m.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		names = append(names, name)
		p, ok := m.external.projectByName(name)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
		}
		return p, nil
	}
	item, err := resolveRef(t, m.fixture, t.Context(), "Example/App#41", "")
	if err != nil {
		t.Fatalf("ResolveItem full name error: %v", err)
	}
	checkRefItem(t, m, item, m.unitA)
	if len(names) != 1 || names[0] != "Example/App" {
		t.Fatalf("external.Find names = %v, want [Example/App]", names)
	}
}

// TestRefNoDefaultProject checks references with sessions that have no default project.
func TestRefNoDefaultProject(t *testing.T) {
	t.Parallel()
	m := newRefModel(t)
	m.sessions.add("nomad", 0)
	ctx := withSession(t.Context(), "nomad")

	item, err := resolveRef(t, m.fixture, ctx, strconv.Itoa(int(m.unitA)), "")
	if err != nil {
		t.Fatalf("ResolveItem id with no default project: %v", err)
	}
	checkRefItem(t, m, item, m.unitA)

	item, err = resolveRef(t, m.fixture, ctx, "example/app#41", "")
	if err != nil {
		t.Fatalf("ResolveItem full name with no default project: %v", err)
	}
	checkRefItem(t, m, item, m.unitA)

	_, err = resolveRef(t, m.fixture, ctx, "#41", "")
	requireRefError(t, err, apperr.InvalidArgument)

	item, err = resolveRef(t, m.fixture, ctx, "#41", "example/app")
	if err != nil {
		t.Fatalf("ResolveItem #issue with explicit project and no default project: %v", err)
	}
	checkRefItem(t, m, item, m.unitA)

	item, err = resolveRef(t, m.fixture, t.Context(), strconv.Itoa(int(m.unitA)), "")
	if err != nil {
		t.Fatalf("ResolveItem id without session: %v", err)
	}
	checkRefItem(t, m, item, m.unitA)

	item, err = resolveRef(t, m.fixture, t.Context(), "example/app#41", "")
	if err != nil {
		t.Fatalf("ResolveItem full name without session: %v", err)
	}
	checkRefItem(t, m, item, m.unitA)
}

// TestRefProjectMismatch checks an explicit project must match the resolved item project.
func TestRefProjectMismatch(t *testing.T) {
	t.Parallel()
	m := newRefModel(t)

	cases := []struct {
		name    string
		ref     string
		project string
	}{
		{name: "id", ref: strconv.Itoa(int(m.unitA)), project: "other/lib"},
		{name: "other id", ref: strconv.Itoa(int(m.taskB)), project: "example/app"},
		{name: "full name", ref: "example/app#41", project: "other/lib"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveRef(t, m.fixture, t.Context(), tc.ref, tc.project)
			coded := requireRefError(t, err, apperr.InvalidArgument)
			if !strings.Contains(coded.Detail, tc.project) {
				t.Errorf("detail %q does not name project %q", coded.Detail, tc.project)
			}
		})
	}
}

// TestRefInvalidForms checks malformed item references list the three valid forms.
func TestRefInvalidForms(t *testing.T) {
	t.Parallel()
	m := newRefModel(t)

	cases := []string{
		"",
		" ",
		"abc",
		"12a",
		"+12",
		"-12",
		"012",
		" 12",
		"12 ",
		"#",
		"#abc",
		"#012",
		"#-1",
		"#+1",
		"# 41",
		"example/app",
		"example/app#",
		"example/app#abc",
		"example/app#012",
		"example/app#-1",
		"example/app#41 ",
		" example/app#41",
		"a#b#1",
	}
	for _, ref := range cases {
		ref := ref
		t.Run(strconv.Quote(ref), func(t *testing.T) {
			_, err := resolveRef(t, m.fixture, t.Context(), ref, "")
			coded := requireRefError(t, err, apperr.InvalidArgument)
			for _, form := range []string{"12", "#41", "example/app#41"} {
				if !strings.Contains(coded.Detail, form) {
					t.Errorf("detail %q does not list form %q", coded.Detail, form)
				}
			}
		})
	}
}
