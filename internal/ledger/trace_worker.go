package ledger

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	traceWorkerName   = "origin-traces"
	traceRoundBudget  = 2 * time.Minute
	traceTimeoutLimit = 3
	traceIssueTypeBug = "Bug"
)

type traceWorker struct {
	s    *service
	loop *worker.Loop

	mu      sync.Mutex
	started bool
	stopped bool
}

func newTraceWorker(s *service) *traceWorker {
	w := &traceWorker{s: s}
	w.loop = worker.New(s.clock, worker.Options{
		Name:  traceWorkerName,
		Every: time.Minute,
	}, w.run)
	return w
}

func (w *traceWorker) start(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started || w.stopped {
		return nil
	}
	w.started = true
	w.loop.Start(ctx)
	return nil
}

func (w *traceWorker) stop() {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	w.loop.Stop()
}

func (w *traceWorker) wake() {
	w.loop.Wake()
}

func (w *traceWorker) idle() bool {
	return w.loop.Idle()
}

func (s *service) wakeTraces() {
	if s.traces != nil {
		s.traces.wake()
	}
}

type traceFixSnapshot struct {
	Commit   string
	State    string
	Detail   string
	Timeouts int
	TracedAt *time.Time
}

type traceSnapshot struct {
	EventID   EventID
	ItemID    ItemID
	ProjectID external.ProjectID
	State     string
	Detail    string
	TracedAt  *time.Time
	Fixes     []traceFixSnapshot
}

type traceCandidateRow struct {
	EventID   EventID            `gorm:"column:event_id"`
	ItemID    ItemID             `gorm:"column:item_id"`
	ProjectID external.ProjectID `gorm:"column:project_id"`
	Issue     *int               `gorm:"column:issue"`
	State     string             `gorm:"column:state"`
	Detail    string             `gorm:"column:detail"`
	TracedAt  *time.Time         `gorm:"column:traced_at"`
}

type traceFactError struct {
	project external.ProjectID
	err     error
}

func (w *traceWorker) run(ctx context.Context) error {
	if w.s.external == nil {
		return fmt.Errorf("ledger: origin trace worker has no external service")
	}
	snapshots, factErrors, err := w.loadTraceSnapshots(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	for _, factErr := range factErrors {
		log.FromContext(ctx).Warn("ledger: leaving origin traces for the next run",
			"project", factErr.project,
			"reason", fmt.Sprintf("reading project facts: %v", factErr.err))
	}
	for _, snap := range snapshots {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err := w.processLanding(ctx, snap); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			log.FromContext(ctx).Error("ledger: leaving origin trace for the next run",
				"event", snap.EventID,
				"reason", err.Error())
		}
	}
	return nil
}

func (w *traceWorker) loadTraceSnapshots(ctx context.Context) ([]traceSnapshot, []traceFactError, error) {
	var snapshots []traceSnapshot
	var factErrors []traceFactError
	err := dbtx.Read(ctx, w.s.db, func(tx *gorm.DB) error {
		var rows []traceCandidateRow
		if err := tx.Raw(`
			SELECT ot.event_id AS event_id, ot.item_id AS item_id, i.project_id AS project_id,
			       i.issue AS issue, ot.state AS state, ot.detail AS detail, ot.traced_at AS traced_at
			FROM origin_traces AS ot
			JOIN events AS e ON e.id = ot.event_id
			JOIN items AS i ON i.id = ot.item_id
			WHERE ot.state = ? AND e.deleted_at IS NULL
			  AND EXISTS (SELECT 1 FROM origin_trace_fixes AS f WHERE f.event_id = ot.event_id)
			ORDER BY ot.event_id ASC
		`, TracePending).Scan(&rows).Error; err != nil {
			return fmt.Errorf("ledger: finding pending origin traces: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		ids := make([]int64, len(rows))
		for i, row := range rows {
			ids[i] = int64(row.EventID)
		}
		var fixRows []originTraceFixRow
		if err := forEachIDChunk(ids, func(chunk []int64) error {
			var rows []originTraceFixRow
			if err := tx.Where("event_id IN ?", chunk).
				Order("event_id ASC, fix_commit ASC").Find(&rows).Error; err != nil {
				return fmt.Errorf("ledger: loading origin trace fixes: %w", err)
			}
			fixRows = append(fixRows, rows...)
			return nil
		}); err != nil {
			return err
		}
		fixesByEvent := make(map[EventID][]traceFixSnapshot, len(rows))
		for _, row := range fixRows {
			fixesByEvent[row.EventID] = append(fixesByEvent[row.EventID], traceFixSnapshot{
				Commit:   row.FixCommit,
				State:    row.State,
				Detail:   row.Detail,
				Timeouts: row.Timeouts,
				TracedAt: row.TracedAt,
			})
		}

		factsByProject := make(map[external.ProjectID]map[int]string)
		seenProjects := make(map[external.ProjectID]bool)
		for _, row := range rows {
			if seenProjects[row.ProjectID] {
				continue
			}
			seenProjects[row.ProjectID] = true
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			projectFacts, factErr := w.s.external.Facts(tx, row.ProjectID)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if factErr != nil {
				factErrors = append(factErrors, traceFactError{project: row.ProjectID, err: factErr})
				continue
			}
			types := make(map[int]string, len(projectFacts.Issues))
			for _, issue := range projectFacts.Issues {
				types[issue.Number] = issue.Type
			}
			factsByProject[row.ProjectID] = types
		}

		for _, row := range rows {
			if row.Issue == nil || *row.Issue <= 0 {
				continue
			}
			types, ok := factsByProject[row.ProjectID]
			if !ok {
				continue
			}
			issueType, ok := types[*row.Issue]
			if !ok || issueType != traceIssueTypeBug {
				continue
			}
			fixes := fixesByEvent[row.EventID]
			if len(fixes) == 0 {
				continue
			}
			snapshots = append(snapshots, traceSnapshot{
				EventID:   row.EventID,
				ItemID:    row.ItemID,
				ProjectID: row.ProjectID,
				State:     row.State,
				Detail:    row.Detail,
				TracedAt:  row.TracedAt,
				Fixes:     fixes,
			})
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return snapshots, factErrors, nil
}

type traceFixOutcome struct {
	Commit   string
	State    string
	Detail   string
	Timeouts int
	TracedAt time.Time
	Blamed   []external.Blamed
}

func traceTimeValue(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return value.UTC()
}

func orderTraceFixes(fixes []traceFixSnapshot) []traceFixSnapshot {
	untried := make([]traceFixSnapshot, 0, len(fixes))
	pending := make([]traceFixSnapshot, 0, len(fixes))
	for _, fix := range fixes {
		switch fix.State {
		case TraceFixUntried:
			untried = append(untried, fix)
		case TracePending:
			pending = append(pending, fix)
		}
	}
	sort.SliceStable(untried, func(i, j int) bool { return untried[i].Commit < untried[j].Commit })
	sort.SliceStable(pending, func(i, j int) bool {
		ti, tj := traceTimeValue(pending[i].TracedAt), traceTimeValue(pending[j].TracedAt)
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return pending[i].Commit < pending[j].Commit
	})
	return append(untried, pending...)
}

func traceErrorDetail(err error) string {
	if err == nil {
		return ""
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) && appErr.Detail != "" {
		return appErr.Detail
	}
	return err.Error()
}

func traceFixOutcomeFromResult(fix traceFixSnapshot, blamed []external.Blamed, err error, at time.Time) traceFixOutcome {
	out := traceFixOutcome{
		Commit:   fix.Commit,
		Timeouts: fix.Timeouts,
		TracedAt: at.UTC(),
	}
	if err == nil {
		out.State = TraceReady
		out.Timeouts = 0
		out.Blamed = blamed
		return out
	}
	if errors.Is(err, external.ErrBlameTimeout) {
		timeouts := fix.Timeouts + 1
		if timeouts >= traceTimeoutLimit {
			out.State = TraceUnavailable
			out.Detail = traceDetailTimeoutThrice
			out.Timeouts = traceTimeoutLimit
			return out
		}
		out.State = TracePending
		out.Detail = traceDetailTimeout
		out.Timeouts = timeouts
		return out
	}
	detail := traceErrorDetail(err)
	if code, ok := apperr.CodeOf(err); ok && code == apperr.InvalidArgument {
		out.State = TraceUnavailable
		out.Detail = detail
		return out
	}
	out.State = TracePending
	out.Detail = detail
	return out
}

func (w *traceWorker) processLanding(ctx context.Context, snap traceSnapshot) error {
	started := w.s.clock.Now()
	ordered := orderTraceFixes(snap.Fixes)
	outcomes := make([]traceFixOutcome, 0, len(ordered))
	for _, fix := range ordered {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if w.s.clock.Now().Sub(started) >= traceRoundBudget {
			break
		}
		blamed, err := w.s.external.Blame(ctx, snap.ProjectID, fix.Commit)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if w.s.clock.Now().Sub(started) > traceRoundBudget {
			break
		}
		at := w.s.clock.Now().UTC()
		outcomes = append(outcomes, traceFixOutcomeFromResult(fix, blamed, err, at))
	}
	return w.writeTraceOutcomes(ctx, snap, outcomes)
}

func loadOriginTraceFixes(tx *gorm.DB, eventID EventID) ([]originTraceFixRow, error) {
	var rows []originTraceFixRow
	if err := tx.Where("event_id = ?", eventID).
		Order("fix_commit ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading origin trace fixes for event %d: %w", eventID, err)
	}
	return rows, nil
}

func loadOriginTraceLines(tx *gorm.DB, eventID EventID) ([]originTraceLineRow, error) {
	var rows []originTraceLineRow
	if err := tx.Where("event_id = ?", eventID).
		Order(`fix_commit ASC, "commit" ASC`).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading origin trace lines for event %d: %w", eventID, err)
	}
	return rows, nil
}

func sameTraceTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.UTC().Equal(b.UTC())
}

func traceSnapshotCurrent(tx *gorm.DB, snap traceSnapshot) (bool, error) {
	var events []eventRow
	if err := tx.Select("id, item_id, event, deleted_at").
		Where("id = ?", snap.EventID).Limit(1).Find(&events).Error; err != nil {
		return false, fmt.Errorf("ledger: rechecking event %d for origin trace: %w", snap.EventID, err)
	}
	if len(events) == 0 || events[0].DeletedAt != nil || events[0].ItemID != snap.ItemID {
		return false, nil
	}
	var traces []originTraceRow
	if err := tx.Where("event_id = ?", snap.EventID).Limit(1).Find(&traces).Error; err != nil {
		return false, fmt.Errorf("ledger: rechecking origin trace for event %d: %w", snap.EventID, err)
	}
	if len(traces) == 0 {
		return false, nil
	}
	trace := traces[0]
	if trace.ItemID != snap.ItemID || trace.State != snap.State || trace.Detail != snap.Detail ||
		!sameTraceTimePtr(trace.TracedAt, snap.TracedAt) {
		return false, nil
	}
	fixes, err := loadOriginTraceFixes(tx, snap.EventID)
	if err != nil {
		return false, err
	}
	if len(fixes) != len(snap.Fixes) {
		return false, nil
	}
	for i := range fixes {
		fix := fixes[i]
		want := snap.Fixes[i]
		if fix.FixCommit != want.Commit || fix.State != want.State || fix.Detail != want.Detail ||
			fix.Timeouts != want.Timeouts || !sameTraceTimePtr(fix.TracedAt, want.TracedAt) {
			return false, nil
		}
	}
	return true, nil
}

func (w *traceWorker) writeTraceOutcomes(ctx context.Context, snap traceSnapshot, outcomes []traceFixOutcome) error {
	return dbtx.Write(ctx, w.s.db, func(tx *gorm.DB) error {
		current, err := traceSnapshotCurrent(tx, snap)
		if err != nil {
			return err
		}
		if !current {
			return nil
		}
		for _, out := range outcomes {
			if applyErr := w.applyTraceOutcome(tx, snap, out); applyErr != nil {
				return applyErr
			}
		}
		fixes, err := loadOriginTraceFixes(tx, snap.EventID)
		if err != nil {
			return err
		}
		lines, err := loadOriginTraceLines(tx, snap.EventID)
		if err != nil {
			return err
		}
		now := w.s.clock.Now().UTC()
		state, detail, tracedAt := deriveOriginTrace(snap.ItemID, fixes, lines, now)
		if state != TracePending {
			if err := tx.Where("event_id = ? AND origin_item_id = ?", snap.EventID, snap.ItemID).
				Delete(&originTraceLineRow{}).Error; err != nil {
				return fmt.Errorf("ledger: removing self origin trace lines for event %d: %w", snap.EventID, err)
			}
		}
		var tracedValue any
		if tracedAt != nil {
			tracedValue = tracedAt.UTC()
		}
		if err := tx.Model(&originTraceRow{}).Where("event_id = ?", snap.EventID).Updates(map[string]any{
			"state":     state,
			"detail":    detail,
			"traced_at": tracedValue,
		}).Error; err != nil {
			return fmt.Errorf("ledger: updating origin trace for event %d: %w", snap.EventID, err)
		}
		return nil
	})
}

func (w *traceWorker) applyTraceOutcome(tx *gorm.DB, snap traceSnapshot, out traceFixOutcome) error {
	if err := tx.Model(&originTraceFixRow{}).
		Where("event_id = ? AND fix_commit = ?", snap.EventID, out.Commit).
		Updates(map[string]any{
			"state":     out.State,
			"detail":    out.Detail,
			"timeouts":  out.Timeouts,
			"traced_at": out.TracedAt.UTC(),
		}).Error; err != nil {
		return fmt.Errorf("ledger: updating origin trace fix %s for event %d: %w", out.Commit, snap.EventID, err)
	}
	if out.State != TraceReady {
		return nil
	}
	if err := tx.Where("event_id = ? AND fix_commit = ?", snap.EventID, out.Commit).
		Delete(&originTraceLineRow{}).Error; err != nil {
		return fmt.Errorf("ledger: replacing origin trace lines for fix %s of event %d: %w", out.Commit, snap.EventID, err)
	}
	rows, err := w.traceLineRows(tx, snap, out)
	if err != nil {
		return err
	}
	return insertOriginTraceLines(tx, rows)
}

func (w *traceWorker) traceLineRows(tx *gorm.DB, snap traceSnapshot, out traceFixOutcome) ([]originTraceLineRow, error) {
	sums := make(map[string]int, len(out.Blamed))
	for _, line := range out.Blamed {
		if line.Commit == "" {
			continue
		}
		sums[line.Commit] += line.Lines
	}
	commits := make([]string, 0, len(sums))
	for commit := range sums {
		commits = append(commits, commit)
	}
	sort.Strings(commits)
	rows := make([]originTraceLineRow, 0, len(commits))
	for _, commit := range commits {
		unit, found, err := w.s.UnitOf(tx, snap.ProjectID, commit)
		if err != nil {
			return nil, fmt.Errorf("ledger: finding unit of blamed commit %s: %w", commit, err)
		}
		row := originTraceLineRow{
			EventID:   snap.EventID,
			FixCommit: out.Commit,
			Commit:    commit,
			Lines:     sums[commit],
		}
		if found {
			value := unit
			row.OriginItemID = &value
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func deriveOriginTrace(item ItemID, fixes []originTraceFixRow, lines []originTraceLineRow, now time.Time) (string, string, *time.Time) {
	if len(fixes) == 0 {
		return TracePending, traceDetailFixUnknown, nil
	}
	ordered := append([]originTraceFixRow(nil), fixes...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].FixCommit < ordered[j].FixCommit })

	hasPending := false
	hasUntried := false
	var pending []originTraceFixRow
	var latest *time.Time
	for _, fix := range ordered {
		switch fix.State {
		case TraceFixUntried:
			hasUntried = true
		case TracePending:
			hasPending = true
			pending = append(pending, fix)
		}
		if fix.TracedAt != nil {
			value := fix.TracedAt.UTC()
			if latest == nil || value.After(*latest) {
				copyValue := value
				latest = &copyValue
			}
		}
	}
	if hasPending || hasUntried {
		detail := traceDetailNotTraced
		if hasPending {
			sort.SliceStable(pending, func(i, j int) bool {
				ti, tj := traceTimeValue(pending[i].TracedAt), traceTimeValue(pending[j].TracedAt)
				if !ti.Equal(tj) {
					return ti.Before(tj)
				}
				return pending[i].FixCommit < pending[j].FixCommit
			})
			detail = pending[0].Detail
		}
		return TracePending, detail, latest
	}

	allUnavailable := true
	for _, fix := range ordered {
		if fix.State != TraceUnavailable {
			allUnavailable = false
			break
		}
	}
	traced := now.UTC()
	if allUnavailable {
		reasons := make([]string, 0, len(ordered))
		seen := make(map[string]bool, len(ordered))
		for _, fix := range ordered {
			if fix.Detail == "" || seen[fix.Detail] {
				continue
			}
			seen[fix.Detail] = true
			reasons = append(reasons, fix.Detail)
		}
		return TraceUnavailable, strings.Join(reasons, "; "), &traced
	}

	readyFixes := make(map[string]bool, len(ordered))
	for _, fix := range ordered {
		if fix.State == TraceReady {
			readyFixes[fix.FixCommit] = true
		}
	}
	totalLines := 0
	nonSelfLines := 0
	for _, line := range lines {
		if !readyFixes[line.FixCommit] {
			continue
		}
		totalLines += line.Lines
		if line.OriginItemID == nil || *line.OriginItemID != item {
			nonSelfLines += line.Lines
		}
	}
	if totalLines == 0 {
		return TraceUnavailable, traceDetailNoLines, &traced
	}
	if nonSelfLines == 0 {
		return TraceUnavailable, traceDetailAllSelf, &traced
	}
	return TraceReady, "", &traced
}
