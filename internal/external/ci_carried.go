package external

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

const ciCarriedListMaxPages = 10

type ciCarriedTrackedChange struct {
	Row      ciTrackedRow
	Existing bool
}

// ciCarriedResult is one round's carried-row listing outcome: the selected
// open row, the listing state after the attempt, and the tracked-row changes
// that apply in the same write transaction.
type ciCarriedResult struct {
	Selected       *ciCarriedRow
	Listing        string
	ListFailedAt   time.Time
	ListFailures   int
	Failed         bool
	Truncated      bool
	Runs           []ciRun
	TrackedChanges []ciCarriedTrackedChange
	TrackedDeletes []int64
}

type ciCarriedOverlayKey struct{}

func withCICarriedReadOverlay(ctx context.Context, carried *ciCarriedResult) context.Context {
	if carried == nil || carried.Selected == nil {
		return ctx
	}
	return context.WithValue(ctx, ciCarriedOverlayKey{}, carried)
}

func ciCarriedReadOverlay(ctx context.Context) *ciCarriedResult {
	carried, _ := ctx.Value(ciCarriedOverlayKey{}).(*ciCarriedResult)
	return carried
}

func loadCICarriedOpenRow(tx *gorm.DB, id ProjectID) (ciCarriedRow, bool, error) {
	rows, err := tx.Raw(
		`SELECT "commit", created_at, announced, listing, list_failed_at, list_failures
		 FROM external_ci_carried
		 WHERE project_id = ? AND listing = ?
		 ORDER BY
		   CASE WHEN (list_failed_at IS NULL OR list_failed_at = '') AND list_failures = 0
		        THEN 0 ELSE 1 END ASC,
		   CASE WHEN (list_failed_at IS NULL OR list_failed_at = '') AND list_failures = 0
		        THEN created_at ELSE COALESCE(list_failed_at, '') END ASC,
		   "commit" ASC
		 LIMIT 1`,
		id, ciCarriedListingOpen,
	).Rows()
	if err != nil {
		return ciCarriedRow{}, false, err
	}
	defer func() { _ = rows.Close() }()
	loaded, err := scanCICarriedRows(rows)
	if err != nil {
		return ciCarriedRow{}, false, err
	}
	if len(loaded) == 0 {
		return ciCarriedRow{}, false, nil
	}
	return loaded[0], true, nil
}

// fetchCIHistoryCarried selects at most one open carried row and lists all of
// its runs by commit. Listing failures are recorded on the row and are not CI
// read failures.
func (m *module) fetchCIHistoryCarried(ctx context.Context, in roundInput, budget *ciFetchBudget) (ciCarriedResult, error) {
	var (
		selected ciCarriedRow
		found    bool
		tracked  []ciTrackedRow
	)
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		row, ok, loadErr := loadCICarriedOpenRow(tx, in.Project.ID)
		if loadErr != nil {
			return loadErr
		}
		selected, found = row, ok
		if !found {
			return nil
		}
		loaded, loadErr := loadCITracked(tx, in.Project.ID)
		if loadErr != nil {
			return loadErr
		}
		tracked = loaded
		return nil
	})
	if err != nil {
		return ciCarriedResult{}, err
	}
	if !found {
		return ciCarriedResult{}, nil
	}

	now := m.readNow()
	result := ciCarriedResult{
		Selected:     &selected,
		Listing:      selected.Listing,
		ListFailedAt: selected.ListFailedAt,
		ListFailures: selected.ListFailures,
	}
	logger := speedlog.FromContext(ctx)
	runs, total, truncated, listErr := m.listCICarriedRuns(ctx, in.Project, selected.Commit, budget)
	if listErr != nil {
		result.Failed = true
		result.ListFailedAt = now
		result.ListFailures = selected.ListFailures + 1
		if result.ListFailures == 3 {
			logger.Warn("carried CI run listing failed repeatedly",
				"project", in.Project.Name,
				"commit", selected.Commit,
				"error", listErr,
			)
		}
		return result, nil
	}
	if truncated {
		result.Truncated = true
		result.Listing = ciCarriedListingTruncated
		for _, row := range tracked {
			if row.Commit == selected.Commit {
				result.TrackedDeletes = append(result.TrackedDeletes, row.Run)
			}
		}
		logger.Warn("carried CI run listing truncated",
			"project", in.Project.Name,
			"commit", selected.Commit,
			"total_count", total,
		)
		return result, nil
	}

	result.Listing = ciCarriedListingDone
	result.Runs = runs
	existingByRun := make(map[int64]ciTrackedRow, len(tracked))
	for _, row := range tracked {
		existingByRun[row.Run] = row
	}
	listed := make(map[int64]struct{}, len(runs))
	for _, run := range runs {
		listed[run.ID] = struct{}{}
		existing, exists := existingByRun[run.ID]
		row := ciTrackedRow{
			Run:       run.ID,
			Commit:    selected.Commit,
			CreatedAt: run.CreatedAt,
			TrackedAt: now,
		}
		if exists {
			row = existing
			row.Commit = selected.Commit
			if !run.CreatedAt.IsZero() {
				row.CreatedAt = run.CreatedAt
			}
		} else if row.CreatedAt.IsZero() {
			row.CreatedAt = selected.CreatedAt
		}
		if run.Status != "completed" {
			row.LastReadAt = now
		} else {
			row.LastReadAt = time.Time{}
		}
		result.TrackedChanges = append(result.TrackedChanges, ciCarriedTrackedChange{Row: row, Existing: exists})
	}
	for _, row := range tracked {
		if row.Commit != selected.Commit {
			continue
		}
		if _, ok := listed[row.Run]; ok {
			continue
		}
		result.TrackedDeletes = append(result.TrackedDeletes, row.Run)
	}
	return result, nil
}

func (m *module) listCICarriedRuns(ctx context.Context, project Project, commit string, budget *ciFetchBudget) ([]ciRun, int, bool, error) {
	path := repositoryAPIPath(project.Name) + "/actions/runs"
	base := url.Values{
		"head_sha": {commit},
		"branch":   {project.Target},
		"event":    {"push"},
		"per_page": {strconv.Itoa(ciPageSize)},
	}
	var (
		runs      []ciRun
		total     int
		truncated bool
		seen      = make(map[int64]struct{})
	)
	for page := 1; page <= ciCarriedListMaxPages; page++ {
		query := cloneQuery(base)
		query.Set("page", strconv.Itoa(page))
		if budget != nil {
			budget.count(ciListRequest)
		}
		rawPage, err := readGitHubPage(ctx, m, path, query)
		if err != nil {
			return nil, 0, false, err
		}
		var payload ciRunsPage
		if err := json.Unmarshal(rawPage.Body, &payload); err != nil {
			return nil, 0, false, fmt.Errorf("failed to parse GitHub workflow run list: %w", err)
		}
		if page == 1 {
			total = payload.TotalCount
			truncated = total > ciRunListCap
		}
		for _, item := range payload.Runs {
			run := ciRunOf(item)
			if _, ok := seen[run.ID]; ok {
				continue
			}
			seen[run.ID] = struct{}{}
			runs = append(runs, run)
		}
		if len(payload.Runs) < ciPageSize || (!truncated && len(runs) >= total) {
			break
		}
	}
	if truncated {
		return nil, total, true, nil
	}
	return runs, total, false, nil
}

// apply writes the carried row state and tracked changes in the round's write
// transaction before other tracking updates.
func (r ciCarriedResult) apply(w *snapshotWriter) error {
	if r.Selected == nil {
		return nil
	}
	for _, change := range r.TrackedChanges {
		var err error
		if change.Existing {
			err = w.UpdateCITracked(change.Row)
		} else {
			err = w.InsertCITracked(change.Row)
		}
		if err != nil {
			return err
		}
	}
	for _, run := range r.TrackedDeletes {
		if err := w.DeleteCITracked(run); err != nil {
			return err
		}
	}
	row, exists, err := loadCICarriedByCommit(w.tx, w.project, r.Selected.Commit)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	row.Listing = r.Listing
	row.ListFailedAt = r.ListFailedAt
	row.ListFailures = r.ListFailures
	if r.Selected.Announced > row.Announced {
		row.Announced = r.Selected.Announced
	}
	return w.UpdateCICarried(row)
}

// applyReadState applies the listing outcome to an in-memory read state so the
// later steps of the same round see the listing before it is written.
func (r *ciCarriedResult) applyReadState(state *ciHistoryReadState) {
	if r == nil || r.Selected == nil {
		return
	}
	commit := r.Selected.Commit
	row := *r.Selected
	row.Listing = r.Listing
	row.ListFailedAt = r.ListFailedAt
	row.ListFailures = r.ListFailures
	state.carried[commit] = row

	for _, run := range r.TrackedDeletes {
		if existing, ok := state.trackedByRun[run]; ok && existing.Commit == commit {
			delete(state.trackedByRun, run)
		}
	}
	for _, change := range r.TrackedChanges {
		state.trackedByRun[change.Row.Run] = change.Row
	}
	state.rebuildTracked()

	switch row.Listing {
	case ciCarriedListingTruncated:
		delete(state.unfinished, commit)
	case ciCarriedListingDone:
		pending := 0
		for _, tracked := range state.trackedByRun {
			if tracked.Commit == commit && tracked.LastReadAt.IsZero() {
				pending++
			}
		}
		if ciCarriedListingUnfinished(row.Listing, pending) {
			state.unfinished[commit] = struct{}{}
		} else {
			delete(state.unfinished, commit)
		}
	}
}

func (s *ciHistoryReadState) rebuildTracked() {
	rows := make([]ciTrackedRow, 0, len(s.trackedByRun))
	for _, row := range s.trackedByRun {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		leftEmpty := rows[i].LastReadAt.IsZero()
		rightEmpty := rows[j].LastReadAt.IsZero()
		if leftEmpty != rightEmpty {
			return leftEmpty
		}
		if !rows[i].LastReadAt.Equal(rows[j].LastReadAt) {
			return rows[i].LastReadAt.Before(rows[j].LastReadAt)
		}
		return rows[i].Run < rows[j].Run
	})
	s.tracked = rows
}

// loadCICarriedPendingTracked returns tracked runs with last_read_at empty
// whose commit belongs to a carried row with listing done.
func (m *module) loadCICarriedPendingTracked(ctx context.Context, id ProjectID) ([]ciTrackedRow, error) {
	state, err := m.loadCIHistoryReadState(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]ciTrackedRow, 0)
	for _, row := range state.tracked {
		if !row.LastReadAt.IsZero() {
			continue
		}
		carried, ok := state.carried[row.Commit]
		if !ok || carried.Listing != ciCarriedListingDone {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

// ciCarriedLifecycleAfter computes carried commits whose staged attempts the
// fold must classify in this round and done rows that finished and can be
// deleted once their attempts are processed.
func ciCarriedLifecycleAfter(w *snapshotWriter, preCarried map[string]ciCarriedRow, prePending map[string]int) ([]string, []string, error) {
	postCarried, err := loadCICarriedMap(w.tx, w.project)
	if err != nil {
		return nil, nil, err
	}
	postPending, err := loadCICarriedPendingByCommit(w.tx, w.project)
	if err != nil {
		return nil, nil, err
	}
	postTracked, err := loadCITrackedCountByCommit(w.tx, w.project)
	if err != nil {
		return nil, nil, err
	}
	var finished, deleted []string
	for commit, row := range postCarried {
		if row.Listing != ciCarriedListingDone {
			continue
		}
		if postPending[commit] > 0 {
			continue
		}
		if preRow, had := preCarried[commit]; had && ciCarriedListingUnfinished(preRow.Listing, prePending[commit]) {
			finished = append(finished, commit)
		}
		if postTracked[commit] == 0 {
			deleted = append(deleted, commit)
		}
	}
	sort.Strings(finished)
	sort.Strings(deleted)
	return finished, deleted, nil
}
