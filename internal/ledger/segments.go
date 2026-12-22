package ledger

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

type segmentBackfillRow struct {
	ID        EventID            `gorm:"column:id"`
	ItemID    ItemID             `gorm:"column:item_id"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	Event     Event              `gorm:"column:event"`
	Commit    string             `gorm:"column:commit"`
	Base      string             `gorm:"column:base"`
}

func (l *landing) fillSegments(ctx context.Context) error {
	var pending []segmentBackfillRow
	err := dbtx.Read(ctx, l.s.db, func(tx *gorm.DB) error {
		return tx.Raw(`
			SELECT e.id AS id, e.item_id AS item_id, i.project_id AS project_id,
			       e.event AS event, e."commit" AS "commit", e.base AS "base"
			FROM events AS e
			JOIN items AS i ON i.id = e.item_id
			WHERE e.deleted_at IS NULL
			  AND (e.event = ? OR (e.event = ? AND e.base <> ''))
			  AND NOT EXISTS (SELECT 1 FROM segment_commits AS sc WHERE sc.event_id = e.id)
			ORDER BY i.project_id ASC, e.id ASC
		`, EventBoarded, EventLanded).Scan(&pending).Error
	})
	if err != nil {
		return fmt.Errorf("ledger: finding events to fill segment commits: %w", err)
	}

	warned := landingWarned(ctx)
	warn := func(ev segmentBackfillRow, reason string) {
		l.warnProject(ctx, warned, ev.ProjectID,
			"ledger: leaving segment commits for the next run",
			"event", ev.ID,
			"reason", reason)
	}

	for _, ev := range pending {
		if err := ctx.Err(); err != nil {
			return err
		}
		commits, reason, deferred := l.s.backfillSegmentCommits(ctx, ev)
		if err := ctx.Err(); err != nil {
			return err
		}
		if deferred {
			warn(ev, reason)
			continue
		}
		if err := l.writeBackfilledSegments(ctx, ev, commits); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) backfillSegmentCommits(ctx context.Context, ev segmentBackfillRow) (commits []string, reason string, deferred bool) {
	tipResolved, tipState, tipErr := s.external.ResolveCommit(ctx, ev.ProjectID, ev.Commit)
	baseResolved, baseState, baseErr := s.external.ResolveCommit(ctx, ev.ProjectID, ev.Base)

	if tipState == external.CommitMissing || baseState == external.CommitMissing {
		return []string{ev.Commit}, "", false
	}
	if tipErr != nil || baseErr != nil {
		return nil, backfillResolveReason(ev, tipErr, baseErr), true
	}
	if tipState != external.CommitExists || baseState != external.CommitExists {
		return nil, fmt.Sprintf("segment tip %q is %s, base %q is %s", ev.Commit, tipState, ev.Base, baseState), true
	}

	tip := tipResolved.SHA
	if tip == "" {
		tip = ev.Commit
	}
	base := baseResolved.SHA
	if base == "" {
		base = ev.Base
	}
	tip = strings.ToLower(tip)
	base = strings.ToLower(base)

	commits, err := s.external.SegmentCommits(ctx, ev.ProjectID, tip, base)
	if err != nil {
		if code, ok := apperr.CodeOf(err); ok && code == apperr.InvalidArgument {
			return []string{ev.Commit}, "", false
		}
		return nil, fmt.Sprintf("computing segment commits: %v", err), true
	}
	return commits, "", false
}

func backfillResolveReason(ev segmentBackfillRow, tipErr, baseErr error) string {
	switch {
	case tipErr != nil && baseErr != nil:
		return fmt.Sprintf("resolving tip %q: %v; resolving base %q: %v", ev.Commit, tipErr, ev.Base, baseErr)
	case tipErr != nil:
		return fmt.Sprintf("resolving tip %q: %v", ev.Commit, tipErr)
	default:
		return fmt.Sprintf("resolving base %q: %v", ev.Base, baseErr)
	}
}

func (l *landing) writeBackfilledSegments(ctx context.Context, ev segmentBackfillRow, commits []string) error {
	deduped := make([]string, 0, len(commits))
	seen := make(map[string]bool, len(commits))
	for _, commit := range commits {
		if commit == "" || seen[commit] {
			continue
		}
		seen[commit] = true
		deduped = append(deduped, commit)
	}
	if len(deduped) == 0 {
		return nil
	}

	wrote := false
	err := dbtx.Write(ctx, l.s.db, func(tx *gorm.DB) error {
		var rows []eventRow
		if err := tx.Where("id = ?", ev.ID).Limit(1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		row := rows[0]
		if row.DeletedAt != nil || row.Event != ev.Event || row.Commit != ev.Commit || row.Base != ev.Base {
			return nil
		}
		if row.Event == EventLanded && row.Base == "" {
			return nil
		}
		if row.Event != EventBoarded && row.Event != EventLanded {
			return nil
		}

		var existing int64
		if err := tx.Model(&segmentCommitRow{}).Where("event_id = ?", ev.ID).Count(&existing).Error; err != nil {
			return err
		}
		if existing > 0 {
			return nil
		}

		w := &writer{s: l.s, tx: tx}
		if err := w.writeSegmentCommits(ev.ID, deduped); err != nil {
			return err
		}
		if _, err := backfillLandedTraceFixes(tx, ev, deduped); err != nil {
			return err
		}
		wrote = true
		return nil
	})
	if err != nil {
		return err
	}
	if wrote {
		l.s.wakeTraces()
	}
	return nil
}

type unitOfLandedRow struct {
	ID     EventID `gorm:"column:id"`
	ItemID ItemID  `gorm:"column:item_id"`
	Commit string  `gorm:"column:commit"`
}

type unitOfSegmentEvent struct {
	ID       EventID `gorm:"column:id"`
	ItemID   ItemID  `gorm:"column:item_id"`
	Position int     `gorm:"column:position"`
	Commit   string  `gorm:"column:commit"`
}

func (s *service) UnitOf(tx *gorm.DB, project external.ProjectID, commit string) (ItemID, bool, error) {
	if commit == "" {
		return 0, false, nil
	}

	var landed []unitOfLandedRow
	err := tx.Table("events AS e").
		Select(`e.id AS id, e.item_id AS item_id, e."commit" AS "commit"`).
		Joins("JOIN items AS i ON i.id = e.item_id").
		Where(`i.project_id = ? AND e.deleted_at IS NULL AND e.event = ? AND e."commit" <> ''`, project, EventLanded).
		Order("e.id ASC").
		Scan(&landed).Error
	if err != nil {
		return 0, false, fmt.Errorf("ledger: finding landed commit: %w", err)
	}
	for _, row := range landed {
		if SameCommit(commit, row.Commit) {
			return row.ItemID, true, nil
		}
	}

	var events []unitOfSegmentEvent
	err = tx.Table("events AS e").
		Select(`e.id AS id, e.item_id AS item_id, e.position AS position, e."commit" AS "commit"`).
		Joins("JOIN items AS i ON i.id = e.item_id").
		Where(`i.project_id = ? AND e.deleted_at IS NULL AND e.event IN ? AND e."commit" <> ''`,
			project, []string{string(EventBoarded), string(EventLanded)}).
		Where("EXISTS (SELECT 1 FROM segment_commits AS sc WHERE sc.event_id = e.id)").
		Order("e.item_id ASC, e.position ASC").
		Scan(&events).Error
	if err != nil {
		return 0, false, fmt.Errorf("ledger: finding segment events: %w", err)
	}
	if len(events) == 0 {
		return 0, false, nil
	}

	ids := make([]int64, len(events))
	for i, ev := range events {
		ids[i] = int64(ev.ID)
	}
	var segmentRows []segmentCommitRow
	if err := forEachIDChunk(ids, func(chunk []int64) error {
		var rows []segmentCommitRow
		if err := tx.Where("event_id IN ?", chunk).Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: finding segment commits: %w", err)
		}
		segmentRows = append(segmentRows, rows...)
		return nil
	}); err != nil {
		return 0, false, err
	}
	commitsByEvent := make(map[EventID][]string, len(events))
	for _, row := range segmentRows {
		commitsByEvent[row.EventID] = append(commitsByEvent[row.EventID], row.Commit)
	}

	type keptSegment struct {
		tip   string
		event unitOfSegmentEvent
	}
	kept := make(map[ItemID][]keptSegment)
	for _, ev := range events {
		if len(commitsByEvent[ev.ID]) == 0 {
			continue
		}
		groups := kept[ev.ItemID]
		replaced := false
		for i := range groups {
			if SameCommit(groups[i].tip, ev.Commit) {
				groups[i] = keptSegment{tip: ev.Commit, event: ev}
				replaced = true
				break
			}
		}
		if !replaced {
			groups = append(groups, keptSegment{tip: ev.Commit, event: ev})
		}
		kept[ev.ItemID] = groups
	}

	var bestEvent EventID
	var bestItem ItemID
	found := false
	for _, groups := range kept {
		for _, group := range groups {
			for _, sc := range commitsByEvent[group.event.ID] {
				if SameCommit(commit, sc) {
					if !found || group.event.ID < bestEvent {
						bestEvent = group.event.ID
						bestItem = group.event.ItemID
						found = true
					}
					break
				}
			}
		}
	}
	if !found {
		return 0, false, nil
	}
	return bestItem, true, nil
}
