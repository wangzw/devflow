package external

import (
	"errors"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

type projectRecord struct {
	ID           ProjectID `gorm:"column:id;primaryKey;autoIncrement"`
	RepoID       int64     `gorm:"column:repo_id"`
	Name         string    `gorm:"column:name"`
	Target       string    `gorm:"column:target"`
	Baseline     string    `gorm:"column:baseline"`
	Clone        string    `gorm:"column:clone"`
	RegisteredAt time.Time `gorm:"column:registered_at"`
}

func (projectRecord) TableName() string {
	return "projects"
}

func (r projectRecord) project() Project {
	return Project{
		ID:           r.ID,
		Name:         r.Name,
		Target:       r.Target,
		Baseline:     r.Baseline,
		Clone:        r.Clone,
		RegisteredAt: r.RegisteredAt.UTC(),
	}
}

type cloneRow struct {
	Path   string
	ByUser bool // user-registered; false when added by a session.
}

func (m *module) AddClone(tx *gorm.DB, id ProjectID, clone string) error {
	var count int64
	if err := tx.Model(&projectRecord{}).Where("id = ?", id).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return unknownProject(tx)
	}
	if err := clearOtherProjectClones(tx, id, clone); err != nil {
		return err
	}
	return tx.Exec(
		`INSERT INTO clones (project_id, path, registered_by_user) VALUES (?, ?, 0)
		 ON CONFLICT (project_id, path) DO NOTHING`,
		id, clone,
	).Error
}

func clearOtherProjectClones(tx *gorm.DB, keep ProjectID, path string) error {
	if err := tx.Exec(
		`UPDATE projects SET clone = '' WHERE id <> ? AND clone = ?`,
		keep, path,
	).Error; err != nil {
		return err
	}
	return tx.Exec(
		`DELETE FROM clones WHERE project_id <> ? AND path = ?`,
		keep, path,
	).Error
}

func (m *module) Find(tx *gorm.DB, name string) (Project, error) {
	if !ValidProjectLookupName(name) {
		return Project{}, unknownProject(tx)
	}
	var row projectRecord
	err := tx.Where("name = ? COLLATE NOCASE", name).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Project{}, unknownProject(tx)
	}
	if err != nil {
		return Project{}, err
	}
	return row.project(), nil
}

func (m *module) Get(tx *gorm.DB, id ProjectID) (Project, error) {
	var row projectRecord
	err := tx.Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Project{}, unknownProject(tx)
	}
	if err != nil {
		return Project{}, err
	}
	return row.project(), nil
}

func (m *module) List(tx *gorm.DB) ([]Project, error) {
	var rows []projectRecord
	if err := tx.Order("name COLLATE NOCASE, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Project, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.project())
	}
	return out, nil
}

func (m *module) clonesOf(tx *gorm.DB, id ProjectID) (string, []cloneRow, error) {
	var project projectRecord
	err := tx.Where("id = ?", id).Take(&project).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil, unknownProject(tx)
	}
	if err != nil {
		return "", nil, err
	}

	var rows []struct {
		Path   string `gorm:"column:path"`
		ByUser bool   `gorm:"column:registered_by_user"`
	}
	if err := tx.Table("clones").Where("project_id = ?", id).Order("path").Find(&rows).Error; err != nil {
		return "", nil, err
	}
	all := make([]cloneRow, 0, len(rows)+1)
	present := false
	for _, row := range rows {
		if row.Path == project.Clone {
			present = true
		}
		all = append(all, cloneRow{Path: row.Path, ByUser: row.ByUser})
	}
	if project.Clone != "" && !present {
		all = append(all, cloneRow{Path: project.Clone, ByUser: true})
		slices.SortFunc(all, func(a, b cloneRow) int {
			return strings.Compare(a.Path, b.Path)
		})
	}
	return project.Clone, all, nil
}

// ValidProjectSegment reports whether segment is a valid project name segment:
// non-empty, not "." or "..", and made only of ASCII letters, digits, "-", "_"
// and ".".
func ValidProjectSegment(segment string) bool {
	if segment == "" || segment == "." || segment == ".." {
		return false
	}
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

// ValidProjectName reports whether name is a canonical project name of the form
// owner/repo, with exactly one slash and both segments valid.
func ValidProjectName(name string) bool {
	owner, repo, ok := strings.Cut(name, "/")
	return ok && ValidProjectSegment(owner) && ValidProjectSegment(repo)
}

// ValidProjectLookupName reports whether name is either a canonical project name
// or such a name followed by a non-empty suffix of ASCII digits after "@", as
// used by legacy renaming conflicts.
func ValidProjectLookupName(name string) bool {
	base, suffix, numbered := strings.Cut(name, "@")
	if !numbered {
		return ValidProjectName(base)
	}
	if suffix == "" {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return ValidProjectName(base)
}

func unknownProject(tx *gorm.DB) error {
	var rows []projectRecord
	if err := tx.Order("name COLLATE NOCASE, id").Find(&rows).Error; err != nil {
		return err
	}
	if len(rows) == 0 {
		return apperr.New(apperr.UnknownProject, "no projects are registered")
	}
	names := make([]string, len(rows))
	for i, row := range rows {
		names[i] = row.Name
	}
	return apperr.New(apperr.UnknownProject, "registered projects: %s", strings.Join(names, ", "))
}
