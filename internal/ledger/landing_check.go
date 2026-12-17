package ledger

import (
	"context"
	"fmt"
	"sort"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

type landingCandidate struct {
	item    ItemID
	project external.ProjectID
	boarded EventID
	commit  string
}

type landingBoarded struct {
	id       EventID
	position int
	commit   string
}

type landingCandidateRow struct {
	ItemID    ItemID             `gorm:"column:item_id"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	EventID   EventID            `gorm:"column:event_id"`
	Commit    string             `gorm:"column:commit"`
}

type landingWarningKey struct{}

type landingWarningState struct {
	warned map[external.ProjectID]bool
}

func withLandingWarnings(ctx context.Context) context.Context {
	return context.WithValue(ctx, landingWarningKey{}, &landingWarningState{
		warned: make(map[external.ProjectID]bool),
	})
}

func landingWarned(ctx context.Context) map[external.ProjectID]bool {
	state, ok := ctx.Value(landingWarningKey{}).(*landingWarningState)
	if !ok || state == nil {
		return make(map[external.ProjectID]bool)
	}
	return state.warned
}

func fullCommitID(commit string) bool {
	if len(commit) != 40 && len(commit) != 64 {
		return false
	}
	for i := 0; i < len(commit); i++ {
		switch c := commit[i]; {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

func (l *landing) checkBoarded(ctx context.Context) error {
	candidates, err := l.boardedCandidates(ctx)
	if err != nil {
		return err
	}
	warned := landingWarned(ctx)
	for _, candidate := range candidates {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		commit := candidate.commit
		if !fullCommitID(commit) {
			resolved, resolveErr := l.resolveBoardedCommit(ctx, candidate)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if resolveErr != nil {
				l.warnBoarded(ctx, warned, candidate, resolveErr)
				continue
			}
			commit = resolved
		}
		onTarget, targetErr := l.s.external.OnTarget(ctx, candidate.project, commit)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if targetErr != nil {
			l.warnBoarded(ctx, warned, candidate, targetErr)
			continue
		}
		if !onTarget {
			continue
		}
		if err := l.registerLanded(ctx, candidate, commit); err != nil {
			return err
		}
	}
	return nil
}

func (l *landing) boardedCandidates(ctx context.Context) ([]landingCandidate, error) {
	var rows []landingCandidateRow
	err := dbtx.Read(ctx, l.s.db, func(tx *gorm.DB) error {
		return tx.Raw(`
			SELECT e.item_id AS item_id, i.project_id AS project_id,
			       e.id AS event_id, e."commit" AS "commit"
			FROM events AS e
			JOIN items AS i ON i.id = e.item_id
			WHERE e.event = ? AND e.deleted_at IS NULL
			  AND e.position = (
			      SELECT b.position
			      FROM events AS b
			      WHERE b.item_id = e.item_id AND b.event = ? AND b.deleted_at IS NULL
			      ORDER BY b.position DESC
			      LIMIT 1
			  )
			  AND NOT EXISTS (
			      SELECT 1 FROM events AS x
			      WHERE x.item_id = e.item_id AND x.deleted_at IS NULL
			        AND x.event IN (?, ?) AND x.position > e.position
			  )
			ORDER BY e.item_id ASC
		`, EventBoarded, EventBoarded, EventUnboarded, EventLanded).Scan(&rows).Error
	})
	if err != nil {
		return nil, fmt.Errorf("ledger: listing units with boarded events: %w", err)
	}
	candidates := make([]landingCandidate, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, landingCandidate{
			item:    row.ItemID,
			project: row.ProjectID,
			boarded: row.EventID,
			commit:  row.Commit,
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].project != candidates[j].project {
			return candidates[i].project < candidates[j].project
		}
		return candidates[i].boarded < candidates[j].boarded
	})
	return candidates, nil
}

func latestBoardedIn(tx *gorm.DB, item ItemID) (landingBoarded, bool, error) {
	var rows []eventRow
	err := tx.Select("id, item_id, position, \"commit\"").
		Where("item_id = ? AND event = ? AND deleted_at IS NULL", item, EventBoarded).
		Order("position DESC").
		Limit(1).
		Find(&rows).Error
	if err != nil {
		return landingBoarded{}, false, fmt.Errorf("ledger: loading latest boarded event for item %d: %w", item, err)
	}
	if len(rows) == 0 {
		return landingBoarded{}, false, nil
	}
	row := rows[0]
	return landingBoarded{id: row.ID, position: row.Position, commit: row.Commit}, true, nil
}

func boardingEndedAfterIn(tx *gorm.DB, item ItemID, position int) (bool, error) {
	var rows []eventRow
	err := tx.Select("id").
		Where("item_id = ? AND deleted_at IS NULL AND event IN (?, ?) AND position > ?",
			item, EventUnboarded, EventLanded, position).
		Limit(1).
		Find(&rows).Error
	if err != nil {
		return false, fmt.Errorf("ledger: checking events after board of item %d: %w", item, err)
	}
	return len(rows) > 0, nil
}

func (l *landing) resolveBoardedCommit(ctx context.Context, candidate landingCandidate) (string, error) {
	resolved, state, err := l.s.external.ResolveCommit(ctx, candidate.project, candidate.commit)
	if err != nil {
		return "", err
	}
	switch state {
	case external.CommitExists:
		if resolved.SHA == "" {
			return "", fmt.Errorf("commit %q resolved to an empty ID", candidate.commit)
		}
		return resolved.SHA, nil
	case external.CommitMissing:
		return "", fmt.Errorf("commit %q is missing", candidate.commit)
	case external.CommitUnknown:
		return "", fmt.Errorf("commit %q is unknown", candidate.commit)
	default:
		return "", fmt.Errorf("commit %q resolved with state %q", candidate.commit, state)
	}
}

func (l *landing) warnBoarded(ctx context.Context, warned map[external.ProjectID]bool, candidate landingCandidate, reason error) {
	l.warnProject(ctx, warned, candidate.project,
		"ledger: could not check a boarded unit for landing",
		"item", candidate.item,
		"commit", candidate.commit,
		"error", reason,
	)
}

func (l *landing) warnProject(ctx context.Context, warned map[external.ProjectID]bool, project external.ProjectID, message string, attrs ...any) {
	if warned[project] {
		return
	}
	warned[project] = true
	label := fmt.Sprintf("%d", project)
	var name string
	if err := dbtx.Read(ctx, l.s.db, func(tx *gorm.DB) error {
		row, getErr := l.s.external.Get(tx, project)
		if getErr == nil {
			name = row.Name
		}
		return nil
	}); err == nil && name != "" {
		label = name
	}
	args := make([]any, 0, len(attrs)+4)
	args = append(args, "project", label, "project_id", project)
	args = append(args, attrs...)
	log.FromContext(ctx).Warn(message, args...)
}

func (l *landing) registerLanded(ctx context.Context, candidate landingCandidate, commit string) error {
	return l.s.write(ctx, l.s.clock.Now(), func(w *writer) error {
		boarded, ok, err := latestBoardedIn(w.tx, candidate.item)
		if err != nil {
			return err
		}
		if !ok || boarded.id != candidate.boarded {
			return nil
		}
		ended, err := boardingEndedAfterIn(w.tx, candidate.item, boarded.position)
		if err != nil {
			return err
		}
		if ended {
			return nil
		}
		_, err = w.addEvent(newEvent{
			Item:   candidate.item,
			Event:  EventLanded,
			Commit: commit,
			Causes: []Cause{{Kind: causeKindEvent, ID: int64(boarded.id)}},
		})
		return err
	})
}
