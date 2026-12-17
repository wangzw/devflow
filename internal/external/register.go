package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external/github"
)

const lsRemoteLimit = 30 * time.Second

type repositoryInfo struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	CloneURL      string `json:"clone_url"`
}

type branchRef struct {
	Object struct {
		SHA string `json:"sha"`
	} `json:"object"`
}

type projectRename struct {
	id     ProjectID
	repoID int64
	name   string
}

type registerJob struct {
	repoID        int64
	fullName      string
	defaultBranch string
	target        string
	tip           string
	clone         string
	stale         []string
	renames       []projectRename
	now           time.Time
}

// Register registers the project cloned at path, records path as its
// registered clone, and updates an already registered repository by repo ID.
func (m *module) Register(ctx context.Context, path, target string) (Project, error) {
	if !filepath.IsAbs(path) {
		return Project{}, apperr.New(apperr.InvalidArgument, "路径必须是绝对路径：%s", path)
	}
	if err := m.gh.Authenticate(ctx); err != nil {
		if callerCanceled(ctx, err) {
			return Project{}, err
		}
		return Project{}, apperr.Wrap(apperr.ExternalUnavailable, err, "取得 GitHub 的登录凭据失败：%v", err)
	}

	inspected, err := m.inspectClone(ctx, path)
	if err != nil {
		return Project{}, err
	}
	clone, origin := inspected.clone, inspected.origin
	repo, err := m.githubRepository(ctx, origin.Name)
	if err != nil {
		return Project{}, err
	}
	repoHost, err := cloneURLHost(repo.CloneURL)
	if err != nil {
		return Project{}, apperr.Wrap(apperr.ExternalUnavailable, err, "GitHub 返回的仓库地址无效：%s", repo.CloneURL)
	}
	matches, err := originMatchesHost(ctx, m.clock, m.git, origin, repoHost)
	if err != nil {
		return Project{}, err
	}
	if !matches {
		return Project{}, apperr.New(apperr.InvalidArgument, "origin 的主机与 GitHub 上的仓库地址 %s 不一致：%s", repo.CloneURL, originLabel(origin))
	}

	existing, found, err := m.projectByRepoID(m.db, repo.ID)
	if err != nil {
		return Project{}, err
	}
	branch := target
	fromExisting := false
	switch {
	case branch != "":
	case found:
		branch = existing.Target
		fromExisting = true
	default:
		branch = repo.DefaultBranch
	}
	tip, ok, missingCause, err := m.githubBranchTip(ctx, repo.FullName, branch)
	if err != nil {
		return Project{}, err
	}
	if !ok {
		return Project{}, missingBranchError(repo.FullName, branch, target != "", fromExisting, missingCause)
	}

	if err = m.confirmClone(ctx, clone); err != nil {
		return Project{}, err
	}

	var stale []string
	if found {
		stale, err = m.missingUserClones(existing.ID)
		if err != nil {
			return Project{}, err
		}
	}
	renames, err := m.resolveNameConflicts(ctx, repo.ID, repo.FullName)
	if err != nil {
		return Project{}, err
	}

	result, err := m.saveRegistration(ctx, registerJob{
		repoID:        repo.ID,
		fullName:      repo.FullName,
		defaultBranch: repo.DefaultBranch,
		target:        target,
		tip:           tip,
		clone:         clone,
		stale:         stale,
		renames:       renames,
		now:           m.clock.Now().UTC(),
	})
	if err != nil {
		return Project{}, err
	}
	m.observe(result.ID)
	return result, nil
}

func (m *module) resolveNameConflicts(ctx context.Context, repoID int64, fullName string) ([]projectRename, error) {
	var rows []projectRecord
	if err := m.db.Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	byRepoID := make(map[int64]projectRecord, len(rows))
	for _, row := range rows {
		byRepoID[row.RepoID] = row
	}
	changes := map[int64]string{}
	if row, ok := byRepoID[repoID]; ok && row.Name != fullName {
		changes[repoID] = fullName
	}

	type participant struct {
		repoID  int64
		name    string
		virtual bool
	}
	const maxRounds = 64
	for range maxRounds {
		desired := map[string][]participant{}
		for _, row := range rows {
			name := row.Name
			if planned, ok := changes[row.RepoID]; ok {
				name = planned
			}
			key := strings.ToLower(name)
			desired[key] = append(desired[key], participant{repoID: row.RepoID, name: name})
		}
		if _, ok := byRepoID[repoID]; !ok {
			key := strings.ToLower(fullName)
			desired[key] = append(desired[key], participant{repoID: repoID, name: fullName, virtual: true})
		}
		var conflict []participant
		for _, group := range desired {
			if len(group) > 1 {
				conflict = group
				break
			}
		}
		if conflict == nil {
			renames := make([]projectRename, 0, len(changes))
			for _, row := range rows {
				if planned, ok := changes[row.RepoID]; ok {
					renames = append(renames, projectRename{id: row.ID, repoID: row.RepoID, name: planned})
				}
			}
			return renames, nil
		}
		resolved := false
		for _, p := range conflict {
			if p.virtual {
				continue
			}
			if _, planned := changes[p.repoID]; planned {
				continue
			}
			row := byRepoID[p.repoID]
			info, found, err := m.githubRepositoryByID(ctx, row.RepoID)
			if err != nil {
				return nil, err
			}
			name := fmt.Sprintf("%s@%d", row.Name, row.RepoID)
			if found {
				name = info.FullName
			}
			if name == row.Name {
				return nil, unresolvedNameError()
			}
			changes[row.RepoID] = name
			resolved = true
			break
		}
		if !resolved {
			return nil, unresolvedNameError()
		}
	}
	return nil, unresolvedNameError()
}

func unresolvedNameError() error {
	return apperr.New(apperr.ExternalUnavailable, "GitHub 给出的仓库名字前后不一致，稍后再试")
}

func (m *module) githubRepositoryByID(ctx context.Context, repoID int64) (repositoryInfo, bool, error) {
	page, err := m.gh.Get(ctx, "/repositories/"+strconv.FormatInt(repoID, 10), nil)
	if err != nil {
		if callerCanceled(ctx, err) {
			return repositoryInfo{}, false, err
		}
		if errors.Is(err, github.ErrNotFound) {
			return repositoryInfo{}, false, nil
		}
		return repositoryInfo{}, false, githubUnavailable(err, "按编号 %d 读取 GitHub 上的仓库失败", repoID)
	}
	var repo repositoryInfo
	if err := json.Unmarshal(page.Body, &repo); err != nil {
		return repositoryInfo{}, false, apperr.Wrap(apperr.ExternalUnavailable, err, "无法解析 GitHub 返回的仓库编号 %d 信息", repoID)
	}
	if repo.ID != repoID || !validProjectName(repo.FullName) {
		return repositoryInfo{}, false, apperr.New(apperr.ExternalUnavailable, "GitHub 返回的仓库编号 %d 信息不完整", repoID)
	}
	return repo, true, nil
}

func (m *module) githubRepository(ctx context.Context, name string) (repositoryInfo, error) {
	page, err := m.gh.Get(ctx, repositoryAPIPath(name), nil)
	if err != nil {
		if callerCanceled(ctx, err) {
			return repositoryInfo{}, err
		}
		if errors.Is(err, github.ErrNotFound) {
			return repositoryInfo{}, apperr.Wrap(apperr.InvalidArgument, err, "GitHub 上看不到仓库 %s：可能仓库不存在，也可能是 gh 的登录没有权限", name)
		}
		return repositoryInfo{}, githubUnavailable(err, "读取 GitHub 上的仓库 %s 失败", name)
	}
	var repo repositoryInfo
	if err := json.Unmarshal(page.Body, &repo); err != nil {
		return repositoryInfo{}, apperr.Wrap(apperr.ExternalUnavailable, err, "无法解析 GitHub 返回的仓库 %s 信息", name)
	}
	if repo.ID <= 0 || !validProjectName(repo.FullName) {
		return repositoryInfo{}, apperr.New(apperr.ExternalUnavailable, "GitHub 返回的仓库 %s 信息不完整", name)
	}
	return repo, nil
}

func (m *module) githubBranchTip(ctx context.Context, name, branch string) (string, bool, error, error) {
	if !validBranchName(branch) {
		return "", false, nil, nil
	}
	path := repositoryAPIPath(name) + "/git/ref/heads/" + url.PathEscape(branch)
	page, err := m.gh.Get(ctx, path, nil)
	if err != nil {
		if callerCanceled(ctx, err) {
			return "", false, nil, err
		}
		if errors.Is(err, github.ErrNotFound) {
			return "", false, err, nil
		}
		return "", false, nil, githubUnavailable(err, "读取仓库 %s 的分支 %s 失败", name, branch)
	}
	var ref branchRef
	if err := json.Unmarshal(page.Body, &ref); err != nil {
		return "", false, nil, apperr.Wrap(apperr.ExternalUnavailable, err, "无法解析 GitHub 返回的分支 %s 信息", branch)
	}
	if ref.Object.SHA == "" {
		return "", false, nil, apperr.New(apperr.ExternalUnavailable, "GitHub 返回的分支 %s 信息不完整", branch)
	}
	return ref.Object.SHA, true, nil, nil
}

func (m *module) confirmClone(ctx context.Context, clone string) error {
	shallow, err := m.git.IsShallow(ctx, clone)
	if err != nil {
		return locateGitError(ctx, err)
	}
	if shallow {
		return apperr.New(apperr.InvalidArgument, "克隆 %s 是浅克隆，历史不完整", clone)
	}

	limited, cancel := withLimit(ctx, m.clock, lsRemoteLimit)
	defer cancel()
	if _, err := m.git.RemoteHeads(limited, clone); err != nil {
		if callerCanceled(ctx, err) {
			return err
		}
		if limited.Err() != nil && errors.Is(err, context.Cause(limited)) {
			return apperr.Wrap(apperr.ExternalUnavailable, err, "在克隆 %s 里执行 git ls-remote 超时（%s）", clone, lsRemoteLimit)
		}
		return apperr.Wrap(apperr.ExternalUnavailable, err, "在克隆 %s 里执行 git ls-remote 失败：%v", clone, err)
	}
	return nil
}

func (m *module) missingUserClones(projectID ProjectID) ([]string, error) {
	var paths []string
	if err := m.db.Table("clones").
		Where("project_id = ? AND registered_by_user = 1", projectID).
		Order("path").
		Pluck("path", &paths).Error; err != nil {
		return nil, err
	}
	var missing []string
	for _, path := range paths {
		if userCloneGone(path) {
			missing = append(missing, path)
		}
	}
	return missing, nil
}

func userCloneGone(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
	}
	return !info.IsDir()
}

func (m *module) projectByRepoID(db *gorm.DB, repoID int64) (projectRecord, bool, error) {
	var row projectRecord
	err := db.Where("repo_id = ?", repoID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return projectRecord{}, false, nil
	}
	if err != nil {
		return projectRecord{}, false, err
	}
	return row, true, nil
}

func (m *module) saveRegistration(ctx context.Context, job registerJob) (Project, error) {
	if ctx.Err() != nil {
		return Project{}, context.Cause(ctx)
	}
	var result Project
	err := dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		existing, found, err := m.projectByRepoID(tx, job.repoID)
		if err != nil {
			return err
		}
		if err := applyProjectRenames(tx, job.renames); err != nil {
			return err
		}
		if found {
			name := job.fullName
			target := existing.Target
			baseline := existing.Baseline
			targetChanged := false
			if job.target != "" && job.target != existing.Target {
				target = job.target
				baseline = job.tip
				targetChanged = true
			}
			if existing.Name != name || existing.Target != target || existing.Baseline != baseline || existing.Clone != job.clone {
				if err := tx.Exec(
					`UPDATE projects SET name = ?, target = ?, baseline = ?, clone = ? WHERE id = ?`,
					name, target, baseline, job.clone, existing.ID,
				).Error; err != nil {
					return err
				}
			}
			for _, stale := range job.stale {
				if err := tx.Exec(
					`DELETE FROM clones WHERE project_id = ? AND path = ? AND registered_by_user = 1`,
					existing.ID, stale,
				).Error; err != nil {
					return err
				}
			}
			if err := clearOtherProjectClones(tx, existing.ID, job.clone); err != nil {
				return err
			}
			if err := upsertUserClone(tx, existing.ID, job.clone); err != nil {
				return err
			}
			if targetChanged {
				if err := m.clearTarget(tx, existing.ID); err != nil {
					return err
				}
			}
			var out projectRecord
			if err := tx.Where("id = ?", existing.ID).Take(&out).Error; err != nil {
				return err
			}
			result = out.project()
			return nil
		}

		target := job.target
		if target == "" {
			target = job.defaultBranch
		}
		record := projectRecord{
			RepoID:       job.repoID,
			Name:         job.fullName,
			Target:       target,
			Baseline:     job.tip,
			Clone:        job.clone,
			RegisteredAt: job.now,
		}
		if err := tx.Create(&record).Error; err != nil {
			return err
		}
		if err := clearOtherProjectClones(tx, record.ID, job.clone); err != nil {
			return err
		}
		if err := upsertUserClone(tx, record.ID, job.clone); err != nil {
			return err
		}
		var out projectRecord
		if err := tx.Where("id = ?", record.ID).Take(&out).Error; err != nil {
			return err
		}
		result = out.project()
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return Project{}, context.Cause(ctx)
		}
		return Project{}, err
	}
	return result, nil
}

func applyProjectRenames(tx *gorm.DB, renames []projectRename) error {
	if len(renames) == 0 {
		return nil
	}
	for _, rename := range renames {
		if err := tx.Exec(
			`UPDATE projects SET name = ? WHERE id = ?`,
			fmt.Sprintf("~rename~%d", rename.id), rename.id,
		).Error; err != nil {
			return err
		}
	}
	for _, rename := range renames {
		if err := tx.Exec(
			`UPDATE projects SET name = ? WHERE id = ?`,
			rename.name, rename.id,
		).Error; err != nil {
			return err
		}
	}
	return nil
}

func upsertUserClone(tx *gorm.DB, id ProjectID, clone string) error {
	return tx.Exec(
		`INSERT INTO clones (project_id, path, registered_by_user) VALUES (?, ?, 1)
		 ON CONFLICT (project_id, path) DO UPDATE SET registered_by_user = 1`,
		id, clone,
	).Error
}

func repositoryAPIPath(name string) string {
	owner, repo, _ := strings.Cut(name, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

func cloneURLHost(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	host := parsed.Hostname()
	if host == "" {
		return "", errors.New("地址缺少主机")
	}
	return host, nil
}

func githubUnavailable(err error, format string, args ...any) error {
	detail := fmt.Sprintf(format, args...)
	return apperr.Wrap(apperr.ExternalUnavailable, err, "%s：%v", detail, err)
}

func callerCanceled(ctx context.Context, err error) bool {
	if ctx.Err() == nil {
		return false
	}
	return errors.Is(err, context.Cause(ctx))
}

func missingBranchError(repoName, branch string, explicit, fromExisting bool, cause error) error {
	wrap := func(format string, args ...any) error {
		if cause != nil {
			return apperr.Wrap(apperr.InvalidArgument, cause, format, args...)
		}
		return apperr.New(apperr.InvalidArgument, format, args...)
	}
	switch {
	case fromExisting:
		return wrap("仓库 %s 上原来登记的目标分支 %q 已经不存在，请指定目标分支", repoName, branch)
	case explicit:
		if !validBranchName(branch) {
			return wrap("仓库 %s 上没有目标分支 %q（分支名不合法）", repoName, branch)
		}
		return wrap("仓库 %s 上没有目标分支 %q", repoName, branch)
	default:
		return wrap("仓库 %s 上没有默认分支 %q；仓库可能还没有提交，请先推送一个提交", repoName, branch)
	}
}

// validBranchName reports whether name passes git's check-ref-format --branch rules.
func validBranchName(name string) bool {
	if name == "" || name == "HEAD" || strings.HasPrefix(name, "-") {
		return false
	}
	if name[0] == '/' || name[len(name)-1] == '/' || name[len(name)-1] == '.' {
		return false
	}
	if strings.Contains(name, "//") || strings.Contains(name, "..") || strings.Contains(name, "@{") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f || c == ' ' || c == '~' || c == '^' || c == ':' ||
			c == '?' || c == '*' || c == '[' || c == '\\' {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
