package external

import (
	"path/filepath"
	"testing"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func openModule(t testing.TB, o Options, extra ...core.Module) *module {
	t.Helper()
	if o.GH == "" {
		gh, err := filepath.Abs(filepath.Join("testdata", "gh"))
		if err != nil {
			t.Fatalf("resolve testdata/gh: %v", err)
		}
		o.GH = gh
	}
	modules := make([]core.Module, 0, 1+len(extra))
	modules = append(modules, Module(o))
	modules = append(modules, extra...)
	handle := dbtest.Open(t, modules...)
	return newModule(o, handle)
}

func addProject(t testing.TB, m *module, p Project, clone string) ProjectID {
	t.Helper()
	var id ProjectID
	err := dbtx.Write(t.Context(), m.db, func(tx *gorm.DB) error {
		var repoID int64
		if err := tx.Raw(`SELECT COALESCE(MAX(repo_id), 0) + 1 FROM projects`).Scan(&repoID).Error; err != nil {
			return err
		}
		record := projectRecord{
			ID:           p.ID,
			RepoID:       repoID,
			Name:         p.Name,
			Target:       p.Target,
			Baseline:     p.Baseline,
			Clone:        clone,
			RegisteredAt: p.RegisteredAt,
		}
		if err := tx.Create(&record).Error; err != nil {
			return err
		}
		if clone != "" {
			if err := upsertUserClone(tx, record.ID, clone); err != nil {
				return err
			}
		}
		id = record.ID
		return nil
	})
	if err != nil {
		t.Fatalf("addProject(%s): %v", p.Name, err)
	}
	return id
}

func runPart(t testing.TB, m *module, id ProjectID, p part) error {
	t.Helper()
	in, err := m.loadRound(t.Context(), id)
	if err != nil {
		return err
	}
	if p.source == SourceGitHub {
		if err = m.gh.Authenticate(t.Context()); err != nil {
			return err
		}
	}
	a, err := p.read(t.Context(), in)
	if err != nil {
		return err
	}
	if a == nil {
		return nil
	}
	return m.commitPart(t.Context(), id, a, nil)
}
