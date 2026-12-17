package ledger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type sizeCalculator func(ctx context.Context, id external.ProjectID, tip, base string) (external.Size, error)

type sizeBoarded struct {
	found  bool
	id     EventID
	commit string
	base   string
}

type sizeJob struct {
	eventID   EventID
	itemID    ItemID
	projectID external.ProjectID
	event     Event
	commit    string
	base      string
	by        session.SessionID
	boarded   sizeBoarded
}

type sizeJobRow struct {
	EventID   EventID            `gorm:"column:event_id"`
	ItemID    ItemID             `gorm:"column:item_id"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	Event     Event              `gorm:"column:event"`
	Commit    string             `gorm:"column:commit"`
	Base      string             `gorm:"column:base"`
	By        *session.SessionID `gorm:"column:by"`
}

type sizeEventRow struct {
	ID        EventID            `gorm:"column:id"`
	ItemID    ItemID             `gorm:"column:item_id"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	Event     Event              `gorm:"column:event"`
	Commit    string             `gorm:"column:commit"`
	Base      string             `gorm:"column:base"`
	By        *session.SessionID `gorm:"column:by"`
	DeletedAt *time.Time         `gorm:"column:deleted_at"`
}

type foreignSizeRow struct {
	ID            EventID `gorm:"column:id"`
	ItemID        ItemID  `gorm:"column:item_id"`
	Commit        string  `gorm:"column:commit"`
	SegmentCommit string  `gorm:"column:segment_commit"`
}

func (l *landing) fillSizes(ctx context.Context) error {
	jobs, err := l.loadSizeJobs(ctx)
	if err != nil {
		return err
	}
	warned := landingWarned(ctx)
	for _, job := range jobs {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if job.event != EventSubmitted && job.event != EventLanded {
			continue
		}
		if state, immediate := immediateSizeState(job); immediate {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if _, err := l.recordTerminalSize(ctx, job, state); err != nil {
				return err
			}
			continue
		}
		tip, base := sizeComputeInputs(job)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		size, calcErr := l.s.sizeCalculator(ctx, job.projectID, tip, base)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if calcErr != nil {
			if sizeCalculationCancelled(calcErr) {
				return calcErr
			}
			if code, ok := apperr.CodeOf(calcErr); ok && code == apperr.InvalidArgument {
				if _, err := l.recordTerminalSize(ctx, job, SizeUnavailable); err != nil {
					return err
				}
				continue
			}
			l.warnProject(ctx, warned, job.projectID,
				"ledger: leaving change size for the next run",
				"event", job.eventID,
				"reason", fmt.Sprintf("computing change size: %v", calcErr))
			continue
		}
		wrote, err := l.recordReadySize(ctx, job, size)
		if err != nil {
			return err
		}
		if wrote {
			l.s.wakeSubscribers()
		}
	}
	return nil
}

func (l *landing) loadSizeJobs(ctx context.Context) ([]sizeJob, error) {
	var jobs []sizeJob
	err := dbtx.Read(ctx, l.s.db, func(tx *gorm.DB) error {
		var rows []sizeJobRow
		if err := tx.Raw(`
			SELECT es.event_id AS event_id, e.item_id AS item_id, i.project_id AS project_id,
			       e.event AS event, e."commit" AS "commit", e.base AS base, e."by" AS "by"
			FROM event_sizes AS es
			JOIN events AS e ON e.id = es.event_id
			JOIN items AS i ON i.id = e.item_id
			WHERE es.state = ? AND e.deleted_at IS NULL
			ORDER BY i.project_id ASC, e.id ASC
		`, SizePending).Scan(&rows).Error; err != nil {
			return err
		}
		jobs = make([]sizeJob, len(rows))
		for i, row := range rows {
			job := sizeJob{
				eventID:   row.EventID,
				itemID:    row.ItemID,
				projectID: row.ProjectID,
				event:     row.Event,
				commit:    row.Commit,
				base:      row.Base,
				by:        writeSessionValue(row.By),
			}
			if job.event == EventLanded && job.by == 0 {
				boarded, err := resolveBoardedIn(tx, job.eventID)
				if err != nil {
					return err
				}
				job.boarded = boarded
			}
			jobs[i] = job
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("ledger: finding pending change sizes: %w", err)
	}
	return jobs, nil
}

func resolveBoardedIn(tx *gorm.DB, eventID EventID) (sizeBoarded, error) {
	var causes []eventCauseRow
	if err := tx.Select("event_id, position, kind, ref").
		Where("event_id = ? AND kind = ?", eventID, causeKindEvent).
		Order("position ASC").Limit(1).Find(&causes).Error; err != nil {
		return sizeBoarded{}, fmt.Errorf("ledger: loading causes of landed event %d: %w", eventID, err)
	}
	if len(causes) == 0 || causes[0].Ref <= 0 {
		return sizeBoarded{}, nil
	}
	var rows []eventRow
	if err := tx.Select(`id, event, "commit", base`).
		Where("id = ?", EventID(causes[0].Ref)).Limit(1).Find(&rows).Error; err != nil {
		return sizeBoarded{}, fmt.Errorf("ledger: loading boarded event %d: %w", causes[0].Ref, err)
	}
	if len(rows) == 0 || rows[0].Event != EventBoarded {
		return sizeBoarded{}, nil
	}
	return sizeBoarded{
		found:  true,
		id:     rows[0].ID,
		commit: rows[0].Commit,
		base:   rows[0].Base,
	}, nil
}

func immediateSizeState(job sizeJob) (SizeState, bool) {
	switch job.event {
	case EventSubmitted:
		if job.commit == "" {
			return SizeNoCommits, true
		}
	case EventLanded:
		if job.by != 0 {
			if job.base == "" {
				return SizeUnavailable, true
			}
		} else if !job.boarded.found || job.boarded.commit == "" || job.boarded.base == "" {
			return SizeUnavailable, true
		}
	}
	return "", false
}

func sizeComputeInputs(job sizeJob) (tip, base string) {
	if job.event == EventLanded && job.by == 0 {
		return job.boarded.commit, job.boarded.base
	}
	return job.commit, job.base
}

func sizeCalculationCancelled(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	code, ok := apperr.CodeOf(err)
	return ok && code == apperr.Stopping
}

func (l *landing) recordTerminalSize(ctx context.Context, job sizeJob, state SizeState) (bool, error) {
	var written bool
	err := dbtx.Write(ctx, l.s.db, func(tx *gorm.DB) error {
		current, err := l.sizeJobCurrent(tx, job)
		if err != nil || !current {
			return err
		}
		if err := tx.Model(&sizeRow{}).Where("event_id = ?", job.eventID).
			Update("state", string(state)).Error; err != nil {
			return err
		}
		written = true
		return nil
	})
	return written, err
}

func (l *landing) recordReadySize(ctx context.Context, job sizeJob, size external.Size) (bool, error) {
	var written bool
	err := dbtx.Write(ctx, l.s.db, func(tx *gorm.DB) error {
		current, err := l.sizeJobCurrent(tx, job)
		if err != nil || !current {
			return err
		}
		foreign, err := foreignItemIn(tx, job, size.Commits)
		if err != nil {
			return err
		}
		var foreignValue any
		if foreign != 0 {
			foreignValue = foreign
		}
		updates := map[string]any{
			"state":             string(SizeReady),
			"base":              size.Base,
			"base_derived":      size.BaseDerived,
			"commits":           len(size.Commits),
			"code_files":        size.Code.Files,
			"code_added":        size.Code.Added,
			"code_deleted":      size.Code.Deleted,
			"test_files":        size.Test.Files,
			"test_added":        size.Test.Added,
			"test_deleted":      size.Test.Deleted,
			"docs_files":        size.Docs.Files,
			"docs_added":        size.Docs.Added,
			"docs_deleted":      size.Docs.Deleted,
			"generated_files":   size.Generated.Files,
			"generated_added":   size.Generated.Added,
			"generated_deleted": size.Generated.Deleted,
			"rules":             size.Rules,
			"foreign_item":      foreignValue,
		}
		if err := tx.Model(&sizeRow{}).Where("event_id = ?", job.eventID).Updates(updates).Error; err != nil {
			return err
		}
		w := &writer{s: l.s, tx: tx, at: l.s.clock.Now()}
		if _, err := w.appendChange(Change{
			Project: job.projectID,
			Item:    job.itemID,
			Kind:    ChangeEventSized,
			Ref:     int64(job.eventID),
		}); err != nil {
			return err
		}
		written = true
		return nil
	})
	return written, err
}

func (l *landing) sizeJobCurrent(tx *gorm.DB, job sizeJob) (bool, error) {
	var sizes []sizeRow
	if err := tx.Select("event_id, state").Where("event_id = ?", job.eventID).
		Limit(1).Find(&sizes).Error; err != nil {
		return false, fmt.Errorf("ledger: rechecking change size row for event %d: %w", job.eventID, err)
	}
	if len(sizes) == 0 || sizes[0].State != SizePending {
		return false, nil
	}
	var rows []sizeEventRow
	err := tx.Raw(`
		SELECT e.id AS id, e.item_id AS item_id, i.project_id AS project_id, e.event AS event,
		       e."commit" AS "commit", e.base AS base, e."by" AS "by", e.deleted_at AS deleted_at
		FROM events AS e
		JOIN items AS i ON i.id = e.item_id
		WHERE e.id = ?
	`, job.eventID).Scan(&rows).Error
	if err != nil {
		return false, fmt.Errorf("ledger: rechecking event %d for change size: %w", job.eventID, err)
	}
	if len(rows) == 0 {
		return false, nil
	}
	row := rows[0]
	if row.DeletedAt != nil || row.ItemID != job.itemID || row.ProjectID != job.projectID || row.Event != job.event {
		return false, nil
	}
	if row.Commit != job.commit || row.Base != job.base || writeSessionValue(row.By) != job.by {
		return false, nil
	}
	if job.event == EventLanded && job.by == 0 {
		boarded, err := resolveBoardedIn(tx, job.eventID)
		if err != nil {
			return false, err
		}
		if boarded != job.boarded {
			return false, nil
		}
	}
	return true, nil
}

func foreignItemIn(tx *gorm.DB, job sizeJob, commits []string) (ItemID, error) {
	if len(commits) == 0 {
		return 0, nil
	}
	var rows []foreignSizeRow
	err := tx.Raw(`
		SELECT e.id AS id, e.item_id AS item_id, e."commit" AS "commit",
		       COALESCE(sc."commit", '') AS segment_commit
		FROM events AS e
		JOIN items AS i ON i.id = e.item_id
		LEFT JOIN segment_commits AS sc ON sc.event_id = e.id
		WHERE i.project_id = ? AND i.kind = ? AND e.item_id <> ? AND e.deleted_at IS NULL
		  AND e.event IN (?, ?, ?, ?)
		  AND (e."commit" <> '' OR sc.event_id IS NOT NULL)
		ORDER BY e.id DESC
	`, job.projectID, KindUnit, job.itemID,
		EventSubmitted, EventApproved, EventBoarded, EventLanded).Scan(&rows).Error
	if err != nil {
		return 0, fmt.Errorf("ledger: finding foreign units for event %d: %w", job.eventID, err)
	}
	for _, row := range rows {
		if matchesAnyCommit(row.Commit, commits) || matchesAnyCommit(row.SegmentCommit, commits) {
			return row.ItemID, nil
		}
	}
	return 0, nil
}

func matchesAnyCommit(commit string, commits []string) bool {
	if commit == "" {
		return false
	}
	for _, candidate := range commits {
		if SameCommit(commit, candidate) {
			return true
		}
	}
	return false
}
