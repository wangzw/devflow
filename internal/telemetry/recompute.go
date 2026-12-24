package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
)

const (
	ledgerChangesPageSize = 500
	recomputeBatchSize    = 1000
)

type ledgerUpdate struct {
	change ledger.Change
	isLink bool
	key    linkKey
	linkID ledger.LinkID
}

type activeLedgerUpdate struct {
	update   ledgerUpdate
	links    linkTable
	cursorID int64
}

type ledgerRecompute struct {
	updates []ledgerUpdate
	lastSeq int64
	index   int
	active  *activeLedgerUpdate
}

func copyLinkTable(table linkTable) linkTable {
	out := make(linkTable, len(table))
	for key, id := range table {
		out[key] = id
	}
	return out
}

func isLinkChange(kind string) bool {
	return kind == ledger.ChangeAgentLinked || kind == ledger.ChangeAgentUnlinked
}

func decodeLinkChange(change ledger.Change) (linkKey, ledger.LinkID, error) {
	var data ledger.AgentLinkData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		return linkKey{}, 0, fmt.Errorf("telemetry: decoding agent link change %d: %w", change.Seq, err)
	}
	if (data.Kind != ledger.LinkWorkflow && data.Kind != ledger.LinkAgent) || data.Ref == "" {
		return linkKey{}, 0, fmt.Errorf("telemetry: agent link change %d has invalid kind %q or empty ref", change.Seq, data.Kind)
	}
	return linkKey{kind: data.Kind, ref: data.Ref}, ledger.LinkID(change.Ref), nil
}

func buildLedgerUpdates(links linkTable, changes []ledger.Change) ([]ledgerUpdate, error) {
	updates := make([]ledgerUpdate, 0, len(changes))
	probe := copyLinkTable(links)
	for _, change := range changes {
		update := ledgerUpdate{change: change}
		if isLinkChange(change.Kind) {
			key, id, err := decodeLinkChange(change)
			if err != nil {
				return nil, err
			}
			if err := applyLinkChange(probe, change); err != nil {
				return nil, err
			}
			update.isLink = true
			update.key = key
			update.linkID = id
		}
		updates = append(updates, update)
	}
	return updates, nil
}

func (w *writer) initialLedgerSync(ctx context.Context) error {
	var links []ledger.AgentLink
	var seq int64
	err := dbtx.Read(ctx, w.db, func(tx *gorm.DB) error {
		var err error
		links, err = w.ledger.AgentLinks(tx, ledger.LinkFilter{Active: true})
		if err != nil {
			return fmt.Errorf("telemetry: loading active agent links: %w", err)
		}
		seq, err = loadLedgerSeq(tx)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.links = linkTableFromLinks(links)
	w.ledgerSeq = seq
	return nil
}

func (w *writer) readLedgerChanges(ctx context.Context) ([]ledger.Change, error) {
	after := w.ledgerSeq
	changes := make([]ledger.Change, 0)
	err := dbtx.Read(ctx, w.db, func(tx *gorm.DB) error {
		for {
			page, err := w.ledger.Changes(tx, after, ledgerChangesPageSize)
			if err != nil {
				return fmt.Errorf("telemetry: reading ledger changes after %d: %w", after, err)
			}
			if len(page) == 0 {
				break
			}
			last := page[len(page)-1].Seq
			if last <= after {
				return fmt.Errorf("telemetry: ledger changes after %d are not ordered (last %d)", after, last)
			}
			changes = append(changes, page...)
			after = last
			if len(page) < ledgerChangesPageSize {
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

// syncLedgerChanges loads active links on first use, reads ledger changes after
// the saved sequence, and advances one recompute transaction when changes are
// pending. It reports whether a write transaction ran and whether telemetry
// may continue in the current round.
func (w *writer) syncLedgerChanges(ctx context.Context) (bool, bool) {
	now := w.clk.Now()
	if !w.ledgerSynced {
		if !w.ledgerRetryAt.IsZero() && now.Before(w.ledgerRetryAt) {
			return false, false
		}
		if err := w.initialLedgerSync(ctx); err != nil {
			w.logger.Warn("telemetry ledger links read failed", "error", err)
			w.ledgerRetryAt = now.Add(writerInterval)
			return false, false
		}
		w.setLedgerSynced(true)
		w.ledgerRetryAt = time.Time{}
	}
	if w.pendingLedger != nil {
		if !w.ledgerRetryAt.IsZero() && now.Before(w.ledgerRetryAt) {
			return false, false
		}
		wrote, done, err := w.stepLedgerRecompute(ctx)
		if err != nil {
			w.logger.Warn("telemetry attribution recompute failed", "error", err)
			w.ledgerRetryAt = now.Add(writerInterval)
			return false, false
		}
		if done {
			w.pendingLedger = nil
			w.setLedgerPending(false)
		} else {
			w.setLedgerPending(true)
		}
		if wrote {
			return true, false
		}
		return false, done
	}
	if w.ledgerCheckPending && !w.ledgerRetryAt.IsZero() && now.Before(w.ledgerRetryAt) {
		if w.ledgerBlocked {
			return false, false
		}
		return false, true
	}
	changes, err := w.readLedgerChanges(ctx)
	if err != nil {
		w.logger.Warn("telemetry ledger changes read failed", "error", err)
		w.ledgerBlocked = false
		w.setLedgerCheckPending(true)
		w.ledgerRetryAt = now.Add(writerInterval)
		return false, true
	}
	updates, err := buildLedgerUpdates(w.links, changes)
	if err != nil {
		w.logger.Warn("telemetry ledger changes invalid", "error", err)
		w.ledgerBlocked = true
		w.setLedgerCheckPending(true)
		w.ledgerRetryAt = now.Add(writerInterval)
		return false, false
	}
	w.ledgerBlocked = false
	w.setLedgerCheckPending(false)
	w.ledgerRetryAt = time.Time{}
	if len(updates) == 0 {
		return false, true
	}
	w.pendingLedger = &ledgerRecompute{
		updates: updates,
		lastSeq: updates[len(updates)-1].change.Seq,
	}
	w.setLedgerPending(true)
	wrote, done, err := w.stepLedgerRecompute(ctx)
	if err != nil {
		w.logger.Warn("telemetry attribution recompute failed", "error", err)
		w.ledgerRetryAt = now.Add(writerInterval)
		return false, false
	}
	if done {
		w.pendingLedger = nil
		w.setLedgerPending(false)
	} else {
		w.setLedgerPending(true)
	}
	if wrote {
		return true, false
	}
	return false, done
}

func (w *writer) stepLedgerRecompute(ctx context.Context) (bool, bool, error) {
	state := w.pendingLedger
	if state == nil {
		return false, true, nil
	}
	if state.active == nil {
		for state.index < len(state.updates) && !state.updates[state.index].isLink {
			state.index++
		}
		if state.index >= len(state.updates) {
			if state.lastSeq <= w.ledgerSeq {
				return false, true, nil
			}
			err := dbtx.Write(ctx, w.db, func(tx *gorm.DB) error {
				return saveLedgerSeq(tx, state.lastSeq)
			})
			if err != nil {
				return false, false, err
			}
			w.ledgerSeq = state.lastSeq
			return true, true, nil
		}
		update := state.updates[state.index]
		proposed := copyLinkTable(w.links)
		if err := applyLinkChange(proposed, update.change); err != nil {
			return false, false, err
		}
		state.active = &activeLedgerUpdate{update: update, links: proposed}
	}

	active := state.active
	nextIndex := state.index + 1
	for nextIndex < len(state.updates) && !state.updates[nextIndex].isLink {
		nextIndex++
	}
	doneAfter := nextIndex >= len(state.updates)
	persistSeq := active.update.change.Seq
	if doneAfter {
		persistSeq = state.lastSeq
	}
	var (
		nextCursor = active.cursorID
		more       bool
	)
	err := dbtx.Write(ctx, w.db, func(tx *gorm.DB) error {
		var recomputeErr error
		nextCursor, more, recomputeErr = recomputeAffected(tx, active)
		if recomputeErr != nil {
			return recomputeErr
		}
		if !more {
			if err := saveLedgerSeq(tx, persistSeq); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, false, err
	}
	if more {
		active.cursorID = nextCursor
		return true, false, nil
	}
	w.links = active.links
	w.ledgerSeq = persistSeq
	state.active = nil
	state.index = nextIndex
	return true, doneAfter, nil
}

func recomputeAffected(tx *gorm.DB, active *activeLedgerUpdate) (int64, bool, error) {
	candidates, err := loadAffectedRequests(tx, active)
	if err != nil {
		return active.cursorID, false, err
	}
	more := len(candidates) > recomputeBatchSize
	count := len(candidates)
	if more {
		count = recomputeBatchSize
	}
	nextCursor := active.cursorID
	for i := 0; i < count; i++ {
		row := candidates[i]
		attrs, err := decodeAttrs(row.Attrs)
		if err != nil {
			return active.cursorID, false, fmt.Errorf("telemetry: decoding request %d attrs: %w", row.ID, err)
		}
		attr, err := resolveAttribution(active.links, func(runID RunID, agentID string) (agentRefs, bool, error) {
			return lookupAgent(tx, runID, agentID)
		}, row.RunID, row.AgentID, row.WorkflowRunID)
		if err != nil {
			return active.cursorID, false, fmt.Errorf("telemetry: resolving request %d attribution: %w", row.ID, err)
		}
		old := attributionFromRow(row)
		if old != attr {
			if err := tx.Exec(
				`UPDATE telemetry_events SET attributed = ?, link_id = ? WHERE id = ?`,
				attr.attributed, int64(attr.linkID), row.ID,
			).Error; err != nil {
				return active.cursorID, false, fmt.Errorf("telemetry: updating request %d attribution: %w", row.ID, err)
			}
			if err := applyAttributionDelta(tx, row.SessionID, localDay(row.At), old, attr, requestTokens(attrs)); err != nil {
				return active.cursorID, false, err
			}
		}
		nextCursor = row.ID
	}
	return nextCursor, more, nil
}

func loadAffectedRequests(tx *gorm.DB, active *activeLedgerUpdate) ([]eventRow, error) {
	ref := active.update.key.ref
	rootColumn := "agent_id"
	if active.update.key.kind == ledger.LinkWorkflow {
		rootColumn = "workflow_run_id"
	}
	// CROSS JOIN preserves the outer loop order required for each branch's index.
	query := `WITH RECURSIVE agent_tree(run_id, agent_id) AS (
		SELECT run_id, agent_id FROM telemetry_agents WHERE ` + rootColumn + ` = ?
		UNION
		SELECT child.run_id, child.agent_id FROM telemetry_agents AS child
		JOIN agent_tree AS parent ON child.run_id = parent.run_id AND child.parent_agent_id = parent.agent_id
	), affected(id) AS (
		SELECT e.id FROM telemetry_events AS e
		WHERE e.name = 'api_request' AND e.agent_id = ? AND e.id > ?
		UNION
		SELECT e.id FROM telemetry_events AS e
		WHERE e.name = 'api_request' AND e.workflow_run_id = ? AND e.id > ?
		UNION
		SELECT e.id FROM agent_tree AS t
		CROSS JOIN telemetry_events AS e ON e.run_id = t.run_id AND e.agent_id = t.agent_id
		WHERE e.name = 'api_request' AND e.id > ?
		UNION
		SELECT e.id FROM telemetry_events AS e
		WHERE e.name = 'api_request' AND e.attributed = ? AND e.link_id = ? AND e.id > ?
	)
	SELECT e.id, e.run_id, e.session_id, e.sequence, e.at, e.attrs, e.agent_id, e.workflow_run_id, e.attributed, e.link_id
	FROM affected AS a
	CROSS JOIN telemetry_events AS e ON e.id = a.id
	ORDER BY e.id
	LIMIT ?`
	rows := make([]eventRow, 0, recomputeBatchSize+1)
	if err := tx.Raw(
		query,
		ref,
		ref,
		active.cursorID,
		ref,
		active.cursorID,
		active.cursorID,
		link,
		int64(active.update.linkID),
		active.cursorID,
		recomputeBatchSize+1,
	).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading affected requests: %w", err)
	}
	for i := range rows {
		rows[i].At = normalizeTime(rows[i].At)
	}
	return rows, nil
}

func attributionFromRow(row eventRow) attribution {
	switch row.Attributed {
	case overhead:
		return attribution{attributed: overhead}
	case unattributed:
		return attribution{attributed: unattributed}
	case link:
		if row.LinkID != 0 {
			return attribution{attributed: link, linkID: row.LinkID}
		}
	}
	return attribution{}
}
