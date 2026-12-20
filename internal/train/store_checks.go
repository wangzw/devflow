package train

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// failureRow is the input for one failure record persisted by insertFailure.
type failureRow struct {
	RunID      *int64
	Source     string
	CheckName  string
	AppID      int64
	Context    string
	Test       string
	Job        string
	Conclusion string
	State      string
	LogURL     string
	TargetURL  string
	Evidence   string
}

func canonicalCheckRun(row checkRunRow) checkRunRow {
	row.Started = utcTimePtr(row.Started)
	row.Completed = utcTimePtr(row.Completed)
	return row
}

func (s *store) requireSegmentOwnership(db *gorm.DB, repo string, segmentID int64) error {
	var parent segmentRow
	err := s.handle(db).Table("train_segments").
		Select("repo").
		Where("id = ? AND repo = ?", segmentID, repo).
		Take(&parent).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("segment %d of repo %q: %w", segmentID, repo, gorm.ErrRecordNotFound)
	}
	return err
}

func (s *store) requireRunOwnership(db *gorm.DB, repo string, runID int64) error {
	var parent runRow
	err := s.handle(db).Table("train_runs").
		Select("repo").
		Where("id = ? AND repo = ?", runID, repo).
		Take(&parent).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("run %d of repo %q: %w", runID, repo, gorm.ErrRecordNotFound)
	}
	return err
}

func (s *store) runByGitHubAttempt(db *gorm.DB, repo string, githubRunID int64, attempt int) (runRow, bool, error) {
	if err := requireRepo(repo); err != nil {
		return runRow{}, false, err
	}
	var row runRow
	err := s.handle(db).Table("train_runs").
		Where("repo = ? AND github_run_id = ? AND run_attempt = ?", repo, githubRunID, attempt).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return runRow{}, false, nil
	}
	if err != nil {
		return runRow{}, false, err
	}
	return canonicalRun(row), true, nil
}

func (s *store) runByID(db *gorm.DB, repo string, id int64) (runRow, bool, error) {
	if err := requireRepo(repo); err != nil {
		return runRow{}, false, err
	}
	var row runRow
	err := s.handle(db).Table("train_runs").
		Where("repo = ? AND id = ?", repo, id).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return runRow{}, false, nil
	}
	if err != nil {
		return runRow{}, false, err
	}
	return canonicalRun(row), true, nil
}

func (s *store) segmentHadCheckRequest(tx *gorm.DB, seg segmentRow) (bool, error) {
	if err := requireRepo(seg.Repo); err != nil {
		return false, err
	}
	if seg.CheckPR != nil {
		return true, nil
	}
	if seg.Ended == nil {
		return false, nil
	}
	ended := seg.Ended.UTC()
	var rows []actionRow
	if err := s.handle(tx).Table("train_actions").
		Where("repo = ? AND target = ? AND kind = ? AND created >= ?", seg.Repo, seg.Target, actionKindCloseCheckRequest, ended).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return false, err
	}
	for _, row := range rows {
		var intent struct {
			SegmentID int64 `json:"segment_id"`
		}
		if err := json.Unmarshal([]byte(row.Intent), &intent); err != nil || intent.SegmentID != seg.ID {
			continue
		}
		if !utcTime(row.Created).Before(ended) {
			return true, nil
		}
	}
	return false, nil
}

func (s *store) pendingCancelRunActionsForSegment(tx *gorm.DB, repo, target string, segmentID int64) (map[int64]bool, error) {
	if err := requireRepo(repo); err != nil {
		return nil, err
	}
	var rows []actionRow
	if err := s.handle(tx).Table("train_actions").
		Where("repo = ? AND target = ? AND kind = ? AND status = ?", repo, target, actionKindCancelRun, string(actionPending)).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[int64]bool)
	for _, row := range rows {
		var intent struct {
			RunID     int64 `json:"run_id"`
			SegmentID int64 `json:"segment_id"`
		}
		if err := json.Unmarshal([]byte(row.Intent), &intent); err != nil || intent.RunID <= 0 {
			continue
		}
		if intent.SegmentID == segmentID {
			out[intent.RunID] = true
		}
	}
	return out, nil
}

func (s *store) hasNewerSegmentWithBranchHead(tx *gorm.DB, repo string, id int64, branch, head string) (bool, error) {
	if err := requireRepo(repo); err != nil {
		return false, err
	}
	var count int64
	if err := s.handle(tx).Table("train_segments").
		Where("repo = ? AND id > ? AND branch = ? AND head = ?", repo, id, branch, head).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *store) finishRun(tx *gorm.DB, repo string, id int64, ended time.Time, verdict, conclusion string) (bool, error) {
	if err := requireRepo(repo); err != nil {
		return false, err
	}
	if id <= 0 {
		return false, fmt.Errorf("finish run %d: invalid id", id)
	}
	res := s.handle(tx).Table("train_runs").
		Where("repo = ? AND id = ? AND ended IS NULL", repo, id).
		Updates(map[string]any{
			"ended":      ended.UTC(),
			"verdict":    verdict,
			"conclusion": conclusion,
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

func (s *store) updateRun(db *gorm.DB, row runRow) error {
	if err := requireRepo(row.Repo); err != nil {
		return err
	}
	row = canonicalRun(row)
	updates := map[string]any{
		"github_run_id": row.GitHubRunID,
		"run_attempt":   row.RunAttempt,
		"url":           row.URL,
		"started":       timeValue(row.Started),
		"ended":         timeValue(row.Ended),
		"verdict":       row.Verdict,
		"demand_json":   row.DemandJSON,
		"conclusion":    row.Conclusion,
		"failed_jobs":   row.FailedJobs,
		"failed_tests":  row.FailedTests,
	}
	res := s.handle(db).Table("train_runs").
		Where("repo = ? AND id = ?", row.Repo, row.ID).
		Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("update run %d: %w", row.ID, gorm.ErrRecordNotFound)
	}
	return nil
}

func (s *store) checkRunByRunAndID(db *gorm.DB, repo string, runID, checkRunID int64) (checkRunRow, bool, error) {
	if err := requireRepo(repo); err != nil {
		return checkRunRow{}, false, err
	}
	var row checkRunRow
	err := s.handle(db).Table("train_check_runs").
		Where("repo = ? AND run_id = ? AND check_run_id = ?", repo, runID, checkRunID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return checkRunRow{}, false, nil
	}
	if err != nil {
		return checkRunRow{}, false, err
	}
	return canonicalCheckRun(row), true, nil
}

func (s *store) checkRunByID(db *gorm.DB, repo string, checkRunID int64) (checkRunRow, bool, error) {
	if err := requireRepo(repo); err != nil {
		return checkRunRow{}, false, err
	}
	var row checkRunRow
	err := s.handle(db).Table("train_check_runs").
		Where("repo = ? AND check_run_id = ?", repo, checkRunID).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return checkRunRow{}, false, nil
	}
	if err != nil {
		return checkRunRow{}, false, err
	}
	return canonicalCheckRun(row), true, nil
}

func (s *store) upsertCheckRun(db *gorm.DB, row *checkRunRow) (checkRunRow, bool, error) {
	if row == nil {
		return checkRunRow{}, false, errors.New("upsert check run: nil row")
	}
	if err := requireRepo(row.Repo); err != nil {
		return checkRunRow{}, false, err
	}
	next := canonicalCheckRun(*row)
	existing, found, err := s.checkRunByID(db, next.Repo, next.CheckRunID)
	if err != nil {
		return checkRunRow{}, false, err
	}
	if !found {
		if err := s.insertCheckRun(db, &next); err != nil {
			return checkRunRow{}, false, err
		}
		return next, false, nil
	}
	if existing.Completed != nil && next.Completed == nil {
		return existing, true, nil
	}
	next.ID = existing.ID
	if next.RunID == nil && existing.RunID != nil {
		next.RunID = existing.RunID
	}
	if next.SegmentID == 0 {
		next.SegmentID = existing.SegmentID
	}
	if err := s.updateCheckRun(db, next); err != nil {
		return checkRunRow{}, false, err
	}
	return next, true, nil
}

func (s *store) insertCheckRun(db *gorm.DB, row *checkRunRow) error {
	if row == nil {
		return errors.New("insert check run: nil row")
	}
	if err := requireRepo(row.Repo); err != nil {
		return err
	}
	if err := s.requireSegmentOwnership(db, row.Repo, row.SegmentID); err != nil {
		return fmt.Errorf("insert check run: %w", err)
	}
	if row.RunID != nil {
		if err := s.requireRunOwnership(db, row.Repo, *row.RunID); err != nil {
			return fmt.Errorf("insert check run: %w", err)
		}
	}
	*row = canonicalCheckRun(*row)
	return s.handle(db).Table("train_check_runs").Create(row).Error
}

func (s *store) updateCheckRun(db *gorm.DB, row checkRunRow) error {
	if err := requireRepo(row.Repo); err != nil {
		return err
	}
	if row.SegmentID > 0 {
		if err := s.requireSegmentOwnership(db, row.Repo, row.SegmentID); err != nil {
			return fmt.Errorf("update check run %d: %w", row.ID, err)
		}
	}
	if row.RunID != nil {
		if err := s.requireRunOwnership(db, row.Repo, *row.RunID); err != nil {
			return fmt.Errorf("update check run %d: %w", row.ID, err)
		}
	}
	row = canonicalCheckRun(row)
	updates := map[string]any{
		"name":       row.Name,
		"app_id":     row.AppID,
		"conclusion": row.Conclusion,
		"state":      row.State,
		"started":    timeValue(row.Started),
		"completed":  timeValue(row.Completed),
	}
	if row.RunID != nil {
		updates["run_id"] = *row.RunID
	}
	if row.SegmentID > 0 {
		updates["segment_id"] = row.SegmentID
	}
	query := s.handle(db).Table("train_check_runs").
		Where("repo = ? AND id = ?", row.Repo, row.ID)
	if row.Completed == nil {
		query = query.Where("completed IS NULL")
	}
	res := query.Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("update check run %d: %w", row.ID, gorm.ErrRecordNotFound)
	}
	return nil
}

func (s *store) completeCheckRun(db *gorm.DB, repo string, id int64, state, conclusion string, started, completed *time.Time) error {
	if err := requireRepo(repo); err != nil {
		return err
	}
	updates := map[string]any{
		"state":      state,
		"conclusion": conclusion,
		"started":    timeValue(started),
		"completed":  timeValue(completed),
	}
	return s.handle(db).Table("train_check_runs").
		Where("repo = ? AND id = ? AND completed IS NULL", repo, id).
		Updates(updates).Error
}

func (s *store) checkRunsForRun(db *gorm.DB, repo string, runID int64) ([]checkRunRow, error) {
	if err := requireRepo(repo); err != nil {
		return nil, err
	}
	var rows []checkRunRow
	if err := s.handle(db).Table("train_check_runs").
		Where("repo = ? AND run_id = ?", repo, runID).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []checkRunRow{}
	}
	for i := range rows {
		rows[i] = canonicalCheckRun(rows[i])
	}
	return rows, nil
}

func (s *store) deleteFailuresForSegment(db *gorm.DB, repo string, segmentID int64) error {
	if err := requireRepo(repo); err != nil {
		return err
	}
	return s.handle(db).Table("train_failures").
		Where("repo = ? AND segment_id = ?", repo, segmentID).
		Delete(&failureRecord{}).Error
}

func (s *store) insertFailure(db *gorm.DB, repo string, segmentID int64, row failureRow, diffFilesJSON string, diffFileCount int) error {
	if err := requireRepo(repo); err != nil {
		return err
	}
	if err := s.requireSegmentOwnership(db, repo, segmentID); err != nil {
		return fmt.Errorf("insert failure: %w", err)
	}
	if row.RunID != nil {
		if err := s.requireRunOwnership(db, repo, *row.RunID); err != nil {
			return fmt.Errorf("insert failure: %w", err)
		}
	}
	record := failureRecord{
		Repo:          repo,
		SegmentID:     segmentID,
		RunID:         row.RunID,
		Source:        row.Source,
		CheckName:     row.CheckName,
		AppID:         row.AppID,
		Context:       row.Context,
		Test:          row.Test,
		Job:           row.Job,
		Conclusion:    row.Conclusion,
		State:         row.State,
		LogURL:        row.LogURL,
		TargetURL:     row.TargetURL,
		Evidence:      row.Evidence,
		DiffFilesJSON: diffFilesJSON,
		DiffFileCount: diffFileCount,
	}
	return s.handle(db).Table("train_failures").Create(&record).Error
}

func (s *store) failuresForSegment(db *gorm.DB, repo string, segmentID int64) ([]failureRecord, error) {
	if err := requireRepo(repo); err != nil {
		return nil, err
	}
	var rows []failureRecord
	if err := s.handle(db).Table("train_failures").
		Where("repo = ? AND segment_id = ?", repo, segmentID).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []failureRecord{}
	}
	return rows, nil
}

func (s *store) updateSegmentCheckPR(db *gorm.DB, repo string, segmentID int64, number int) error {
	if err := requireRepo(repo); err != nil {
		return err
	}
	res := s.handle(db).Table("train_segments").
		Where("repo = ? AND id = ?", repo, segmentID).
		UpdateColumn("check_pr", number)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("update segment %d check_pr: %w", segmentID, gorm.ErrRecordNotFound)
	}
	return nil
}

// activeSegmentClaimsCheckPR reports whether an open checking segment in repo,
// optionally limited to target, still claims the pull request number or branch
// and head pair.
func activeSegmentClaimsCheckPR(st *store, db *gorm.DB, repo, target string, number int, branch, head string, excludeSegmentID int64) (bool, error) {
	handle, err := actionHelperHandle(st, db)
	if err != nil {
		return false, err
	}
	if err = requireRepo(repo); err != nil {
		return false, err
	}
	claims := []string{"check_pr = ?"}
	args := []any{number}
	if branch != "" && head != "" {
		claims = append(claims, "(branch = ? AND head = ?)")
		args = append(args, branch, head)
	}
	query := handle.Table("train_segments").
		Where("repo = ? AND ended IS NULL AND state = ?", repo, "checking")
	if target != "" {
		query = query.Where("target = ?", target)
	}
	if excludeSegmentID > 0 {
		query = query.Where("id <> ?", excludeSegmentID)
	}
	var count int64
	if err := query.Where("("+strings.Join(claims, " OR ")+")", args...).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}
