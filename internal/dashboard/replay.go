package dashboard

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
)

const (
	replayDefaultSpan   = 24 * time.Hour
	replayMaxSpan       = 31 * 24 * time.Hour
	replayShortBucket   = 24 * time.Hour
	replayMediumBucket  = 5 * 24 * time.Hour
	replayMaxEvents     = 2000
	replayMaxSessions   = 20
	replayMaxPageBytes  = 1 << 20
	replayShortSeconds  = 60
	replayMediumSeconds = 300
	replayLongSeconds   = 3600
)

type replayReadState struct {
	reader       *reader
	tx           *gorm.DB
	now          time.Time
	from         time.Time
	to           time.Time
	project      external.Project
	projectNames map[external.ProjectID]string
	projectList  []string
}

type replayRecords struct {
	states              []ledger.ItemState
	waits               []ledger.Wait
	pendings            []ledger.Pending
	decisions           []ledger.Decision
	decisionCorrections map[ledger.DecisionID][]ledger.DecisionCorrection
	anomalies           []reconcile.AnomalyRecord
	gaps                []ledger.Span
}

type replayPrepared struct {
	records    replayRecords
	rows       []ledger.EventRecord
	eventViews wireSlice[replayEvent]
	next       *replayEventCursor
	unionIDs   []ledger.ItemID
	items      map[ledger.ItemID]ledger.Item
	names      map[session.SessionID]string
}

// replayProjectsResponse answers a read without a project: the registered project names and nothing else.
type replayProjectsResponse struct {
	Projects wireSlice[string] `json:"projects"`
}

type replayCandidate struct {
	id   session.SessionID
	name string
}

func (m *module) handleReplay(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	now := m.clock.Now()
	var (
		resp     any
		projects []string
	)
	err := dbtx.Read(c.Request.Context(), m.db, func(tx *gorm.DB) error {
		var readErr error
		resp, projects, readErr = m.readReplay(c, tx, now)
		return readErr
	})
	if err != nil {
		if clientErr, ok := replayClientProblem(err, projects); ok {
			err = clientErr
		}
		apperr.Fail(c, err)
		return
	}
	writeReplayJSON(c, resp)
}

func (m *module) readReplay(c *gin.Context, tx *gorm.DB, now time.Time) (any, []string, error) {
	allProjects, err := m.reader.external.List(tx)
	if err != nil {
		return nil, nil, err
	}
	sorted := append([]external.Project(nil), allProjects...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Name != sorted[j].Name {
			return sorted[i].Name < sorted[j].Name
		}
		return sorted[i].ID < sorted[j].ID
	})
	names := make([]string, 0, len(sorted))
	projectNames := make(map[external.ProjectID]string, len(sorted))
	for _, p := range sorted {
		names = append(names, p.Name)
		projectNames[p.ID] = p.Name
	}

	project := c.Query("project")
	if project == "" {
		return replayProjectsResponse{Projects: names}, names, nil
	}
	from, to, err := replayParseRange(c.Query("from"), c.Query("to"), now)
	if err != nil {
		return nil, names, err
	}
	afterRaw := c.Query("after")
	sessionsAfter := c.Query("sessions_after")
	if afterRaw != "" && sessionsAfter != "" {
		return nil, names, apperr.New(apperr.InvalidArgument, "after and sessions_after cannot be used together")
	}
	var after *ledger.Cursor
	if afterRaw != "" {
		after, err = parseReplayEventCursor(afterRaw)
		if err != nil {
			return nil, names, err
		}
	}
	found, err := m.reader.external.Find(tx, project)
	if err != nil {
		return nil, names, err
	}
	if _, ok := projectNames[found.ID]; !ok {
		projectNames[found.ID] = found.Name
	}
	state := &replayReadState{
		reader:       m.reader,
		tx:           tx,
		now:          now,
		from:         from,
		to:           to,
		project:      found,
		projectNames: projectNames,
		projectList:  names,
	}
	switch {
	case after != nil:
		resp, err := state.readEventPage(after)
		return resp, names, err
	case sessionsAfter != "":
		resp, err := state.readSessionsPage(sessionsAfter)
		return resp, names, err
	default:
		resp, err := state.readFirstPage()
		return resp, names, err
	}
}

func replayParseRange(rawFrom, rawTo string, now time.Time) (time.Time, time.Time, error) {
	from := now.Add(-replayDefaultSpan)
	to := now
	var err error
	if rawFrom != "" {
		from, err = time.Parse(time.RFC3339, rawFrom)
		if err != nil {
			return time.Time{}, time.Time{}, apperr.New(apperr.InvalidArgument, "from must be an RFC 3339 time")
		}
	}
	if rawTo != "" {
		to, err = time.Parse(time.RFC3339, rawTo)
		if err != nil {
			return time.Time{}, time.Time{}, apperr.New(apperr.InvalidArgument, "to must be an RFC 3339 time")
		}
	}
	if !to.After(from) {
		return time.Time{}, time.Time{}, apperr.New(apperr.InvalidArgument, "to must be after from")
	}
	if to.Sub(from) > replayMaxSpan {
		return time.Time{}, time.Time{}, apperr.New(apperr.InvalidArgument, "time range must not exceed 31 days")
	}
	return from, to, nil
}

func replayBucketSeconds(from, to time.Time) int {
	span := to.Sub(from)
	switch {
	case span <= replayShortBucket:
		return replayShortSeconds
	case span <= replayMediumBucket:
		return replayMediumSeconds
	default:
		return replayLongSeconds
	}
}

func (r *replayReadState) readFirstPage() (any, error) {
	prepared, err := r.preparePage(true, true, true)
	if err != nil {
		return nil, err
	}
	items, err := r.buildItemEntries(prepared.unionIDs, prepared.items)
	if err != nil {
		return nil, err
	}
	initial, err := r.buildInitial(prepared.records.states, prepared.items)
	if err != nil {
		return nil, err
	}
	waits, err := r.buildWaits(prepared.records.waits, prepared.items, prepared.names)
	if err != nil {
		return nil, err
	}
	pendings, err := r.buildPendings(prepared.records.pendings, prepared.items, prepared.names)
	if err != nil {
		return nil, err
	}
	decisions, err := r.buildDecisions(prepared.records.decisions, prepared.records.decisionCorrections, prepared.names)
	if err != nil {
		return nil, err
	}
	anomalies, err := r.buildAnomalies(prepared.records.anomalies, prepared.items, prepared.names)
	if err != nil {
		return nil, err
	}
	gaps := replayGapViews(prepared.records.gaps)
	candidates, err := r.buildCandidates(prepared.rows, prepared.records, prepared.unionIDs, prepared.items, prepared.names)
	if err != nil {
		return nil, err
	}
	rawSince, err := r.reader.telemetry.RawSinceTx(r.tx)
	if err != nil {
		return nil, err
	}
	bucketSeconds := replayBucketSeconds(r.from, r.to)
	sessions, sessionsNext, err := r.buildSessionsPage(candidates, "", bucketSeconds, rawSince)
	if err != nil {
		return nil, err
	}
	drops, err := r.readDrops()
	if err != nil {
		return nil, err
	}
	projects := make(wireSlice[string], 0, len(r.projectList))
	projects = append(projects, r.projectList...)
	return replayResponse{
		Now:           clock.Local(r.now),
		From:          clock.Local(r.from),
		To:            clock.Local(r.to),
		Projects:      projects,
		BucketSeconds: bucketSeconds,
		RawSince:      clock.Local(rawSince),
		Items:         items,
		Initial:       initial,
		Events:        prepared.eventViews,
		Next:          prepared.next,
		Waits:         waits,
		Pendings:      pendings,
		Decisions:     decisions,
		Anomalies:     anomalies,
		Gaps:          gaps,
		Sessions:      sessions,
		SessionsNext:  sessionsNext,
		Drops:         drops,
	}, nil
}

func (r *replayReadState) readSessionsPage(afterName string) (any, error) {
	prepared, err := r.preparePage(false, false, false)
	if err != nil {
		return nil, err
	}
	candidates, err := r.buildCandidates(prepared.rows, prepared.records, prepared.unionIDs, prepared.items, prepared.names)
	if err != nil {
		return nil, err
	}
	rawSince, err := r.reader.telemetry.RawSinceTx(r.tx)
	if err != nil {
		return nil, err
	}
	bucketSeconds := replayBucketSeconds(r.from, r.to)
	sessions, sessionsNext, err := r.buildSessionsPage(candidates, afterName, bucketSeconds, rawSince)
	if err != nil {
		return nil, err
	}
	return replaySessionsPage{
		Now:          clock.Local(r.now),
		From:         clock.Local(r.from),
		To:           clock.Local(r.to),
		Sessions:     sessions,
		SessionsNext: sessionsNext,
	}, nil
}

func (r *replayReadState) readEventPage(after *ledger.Cursor) (any, error) {
	rows, more, err := r.fetchEvents(after)
	if err != nil {
		return nil, err
	}
	skeletonRows, err := replaySizePrefix(rows, func(row ledger.EventRecord) (int, error) {
		return replayEventJSONSize(replayEventView(row, itemView{}, nil, ""))
	})
	if err != nil {
		return nil, err
	}
	itemIDs := make([]ledger.ItemID, 0, len(skeletonRows))
	for _, row := range skeletonRows {
		itemIDs = append(itemIDs, row.Item)
		itemIDs = append(itemIDs, replayCauseItemIDs(row)...)
	}
	items, err := r.loadItemsAvailable(itemIDs)
	if err != nil {
		return nil, err
	}
	prefixRows, err := replaySizePrefix(skeletonRows, func(row ledger.EventRecord) (int, error) {
		view := itemView{}
		if item, ok := items[row.Item]; ok {
			itemWire, itemErr := r.itemView(item)
			if itemErr != nil {
				return 0, itemErr
			}
			view = itemWire
		}
		causeItems, causeErr := r.causeItemViews(row, items)
		if causeErr != nil {
			return 0, causeErr
		}
		return replayEventJSONSize(replayEventView(row, view, causeItems, ""))
	})
	if err != nil {
		return nil, err
	}
	refs := make(map[session.SessionID]struct{})
	for _, row := range prefixRows {
		replayAddSession(refs, row.By)
	}
	names, err := r.resolveSessionNamesAvailable(replaySessionIDs(refs))
	if err != nil {
		return nil, err
	}
	views, _, next, err := r.paginateResolvedEvents(prefixRows, len(rows), more, items, names)
	if err != nil {
		return nil, err
	}
	return replayEventsPage{
		Now:    clock.Local(r.now),
		From:   clock.Local(r.from),
		To:     clock.Local(r.to),
		Events: views,
		Next:   next,
	}, nil
}

func (r *replayReadState) fetchEvents(after *ledger.Cursor) ([]ledger.EventRecord, bool, error) {
	rows, next, err := r.reader.ledger.EventsBetween(r.tx, r.project.ID, r.from, r.to, after, replayMaxEvents)
	if err != nil {
		return nil, false, err
	}
	return rows, next != nil, nil
}

type replayCombinedLedger interface {
	StatusAndEventsBetween(tx *gorm.DB, project external.ProjectID, from, to time.Time, limit int) ([]ledger.ItemState, []ledger.EventRecord, *ledger.Cursor, error)
}

func (r *replayReadState) fetchEventsAndStatus() ([]ledger.EventRecord, bool, []ledger.ItemState, error) {
	if combined, ok := r.reader.ledger.(replayCombinedLedger); ok {
		states, records, next, err := combined.StatusAndEventsBetween(r.tx, r.project.ID, r.from, r.to, replayMaxEvents)
		if err != nil {
			return nil, false, nil, err
		}
		return records, next != nil, states, nil
	}
	rows, more, err := r.fetchEvents(nil)
	if err != nil {
		return nil, false, nil, err
	}
	states, err := r.reader.ledger.StatusAt(r.tx, r.project.ID, r.from)
	if err != nil {
		return nil, false, nil, err
	}
	return rows, more, states, nil
}

func (r *replayReadState) preparePage(loadGaps, loadParents, fullOutput bool) (*replayPrepared, error) {
	rows, more, states, err := r.fetchEventsAndStatus()
	if err != nil {
		return nil, err
	}
	waits, err := r.reader.ledger.Waits(r.tx, ledger.WaitFilter{Project: r.project.ID, From: r.from, To: r.to})
	if err != nil {
		return nil, err
	}
	pendings, err := r.reader.ledger.Pendings(r.tx, ledger.Filter{Project: r.project.ID, From: r.from, To: r.to})
	if err != nil {
		return nil, err
	}
	decisions, err := r.reader.ledger.Decisions(r.tx, ledger.Filter{Project: r.project.ID, From: r.from, To: r.to})
	if err != nil {
		return nil, err
	}
	var decisionCorrections map[ledger.DecisionID][]ledger.DecisionCorrection
	if fullOutput {
		ids := make([]ledger.DecisionID, len(decisions))
		for i, decision := range decisions {
			ids[i] = decision.ID
		}
		decisionCorrections, err = r.reader.ledger.DecisionCorrections(r.tx, r.project.ID, ids)
		if err != nil {
			return nil, err
		}
	}
	anomalies, err := r.reader.reconcile.History(r.tx, r.project.ID, r.from, r.to)
	if err != nil {
		return nil, err
	}
	var gaps []ledger.Span
	if loadGaps {
		gaps, err = r.reader.reconcile.Gaps(r.tx, r.from, r.to)
		if err != nil {
			return nil, err
		}
	}
	records := replayRecords{
		states:              states,
		waits:               waits,
		pendings:            pendings,
		decisions:           decisions,
		decisionCorrections: decisionCorrections,
		anomalies:           anomalies,
		gaps:                gaps,
	}
	baseIDs := replayItemIDs(nil, states, waits, pendings, decisions, anomalies)

	skeletonRows, err := replaySizePrefix(rows, func(row ledger.EventRecord) (int, error) {
		return replayEventJSONSize(replayEventView(row, itemView{}, nil, ""))
	})
	if err != nil {
		return nil, err
	}
	itemIDs := make([]ledger.ItemID, 0, len(baseIDs)+len(skeletonRows))
	itemIDs = append(itemIDs, baseIDs...)
	for _, row := range skeletonRows {
		itemIDs = append(itemIDs, row.Item)
		itemIDs = append(itemIDs, replayCauseItemIDs(row)...)
	}
	items, err := r.loadItemsAvailable(itemIDs)
	if err != nil {
		return nil, err
	}
	prefixRows, err := replaySizePrefix(skeletonRows, func(row ledger.EventRecord) (int, error) {
		view := itemView{}
		if item, ok := items[row.Item]; ok {
			itemWire, itemErr := r.itemView(item)
			if itemErr != nil {
				return 0, itemErr
			}
			view = itemWire
		}
		causeItems, causeErr := r.causeItemViews(row, items)
		if causeErr != nil {
			return 0, causeErr
		}
		return replayEventJSONSize(replayEventView(row, view, causeItems, ""))
	})
	if err != nil {
		return nil, err
	}
	refs := make(map[session.SessionID]struct{})
	for _, row := range prefixRows {
		replayAddSession(refs, row.By)
	}
	for _, wait := range waits {
		if fullOutput {
			replayAddSession(refs, wait.StartedBy)
			replayAddSession(refs, wait.WaitedSession)
			replayAddSession(refs, wait.EndedBy)
			continue
		}
		for _, id := range replayWaitCandidateIDs(wait) {
			replayAddSession(refs, id)
		}
	}
	for _, pending := range pendings {
		replayAddSession(refs, pending.RaisedBy)
		replayAddSession(refs, pending.ResolvedBy)
	}
	for _, decision := range decisions {
		replayAddSession(refs, decision.By)
	}
	for _, anomaly := range anomalies {
		for _, id := range anomaly.Recipients {
			replayAddSession(refs, id)
		}
	}
	candidateItemIDs := make(map[ledger.ItemID]struct{}, len(baseIDs)+len(prefixRows))
	for _, id := range baseIDs {
		candidateItemIDs[id] = struct{}{}
	}
	for _, row := range prefixRows {
		if row.Item != 0 {
			candidateItemIDs[row.Item] = struct{}{}
		}
	}
	for id := range candidateItemIDs {
		if item, ok := items[id]; ok {
			replayAddSession(refs, item.Owner)
			replayAddSession(refs, item.Assignee)
		}
	}
	names, err := r.resolveSessionNamesAvailable(replaySessionIDs(refs))
	if err != nil {
		return nil, err
	}
	views, included, next, err := r.paginateResolvedEvents(prefixRows, len(rows), more, items, names)
	if err != nil {
		return nil, err
	}
	unionIDs := replayItemIDs(included, states, waits, pendings, decisions, anomalies)
	if loadParents {
		if err := r.loadMissingParents(unionIDs, items); err != nil {
			return nil, err
		}
	}
	return &replayPrepared{
		records:    records,
		rows:       included,
		eventViews: views,
		next:       next,
		unionIDs:   unionIDs,
		items:      items,
		names:      names,
	}, nil
}

func replayParseEventDisplay(record ledger.EventRecord) time.Time {
	if !record.OccurredAt.IsZero() {
		return record.OccurredAt
	}
	return record.At
}

func replayEventView(record ledger.EventRecord, item itemView, causeItems map[ledger.ItemID]itemView, by string) replayEvent {
	causes := make(wireSlice[replayCause], 0, len(record.Causes))
	for _, cause := range record.Causes {
		view := replayCause{
			Kind:    cause.Kind,
			ID:      cause.ID,
			Text:    cause.Text,
			Deleted: cause.Deleted,
		}
		event, question, waitKind, reason := string(cause.Event), cause.Question, cause.WaitKind, cause.Reason
		if cause.Kind == "event" {
			if causeItem, ok := causeItems[cause.Item]; ok {
				view.Item = &causeItem
			}
			view.Event = &event
		}
		if cause.Kind == "decision" || cause.Kind == "pending" {
			view.Question = &question
			view.QuestionHTML = replayInlineHTMLPointer(question)
		}
		if cause.Kind == "wait" {
			view.WaitKind = &waitKind
			view.Reason = &reason
			view.ReasonHTML = replayInlineHTMLPointer(reason)
		}
		causes = append(causes, view)
	}
	return replayEvent{
		ID:          record.ID,
		At:          clock.Local(record.At),
		OccurredAt:  replayOptionalTime(record.OccurredAt),
		DisplayAt:   clock.Local(replayParseEventDisplay(record)),
		By:          by,
		Item:        item,
		Event:       record.Event,
		Commit:      record.Commit,
		Note:        record.Note,
		NoteHTML:    mdtext.RenderBlock(record.Note),
		Reason:      record.Reason,
		ReasonHTML:  mdtext.RenderInline(record.Reason),
		Causes:      causes,
		CorrectedAt: replayOptionalTime(record.CorrectedAt),
		Backfilled:  record.Backfilled,
	}
}

func replayCauseItemIDs(record ledger.EventRecord) []ledger.ItemID {
	var ids []ledger.ItemID
	for _, cause := range record.Causes {
		if cause.Kind == "event" && cause.Item != 0 {
			ids = append(ids, cause.Item)
		}
	}
	return ids
}

func (r *replayReadState) causeItemViews(record ledger.EventRecord, items map[ledger.ItemID]ledger.Item) (map[ledger.ItemID]itemView, error) {
	var views map[ledger.ItemID]itemView
	for _, id := range replayCauseItemIDs(record) {
		item, ok := items[id]
		if !ok {
			continue
		}
		view, err := r.itemView(item)
		if err != nil {
			return nil, err
		}
		if views == nil {
			views = make(map[ledger.ItemID]itemView)
		}
		views[id] = view
	}
	return views, nil
}

func replayEventJSONSize(view replayEvent) (int, error) {
	raw, err := json.Marshal(view)
	if err != nil {
		return 0, err
	}
	return len(raw), nil
}

func replaySizePrefix(rows []ledger.EventRecord, size func(ledger.EventRecord) (int, error)) ([]ledger.EventRecord, error) {
	out := make([]ledger.EventRecord, 0, len(rows))
	total := 2
	for i, row := range rows {
		n, err := size(row)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			out = append(out, row)
			total += n
			if total > replayMaxPageBytes {
				break
			}
			continue
		}
		if len(out) >= replayMaxEvents || total+1+n > replayMaxPageBytes {
			break
		}
		out = append(out, row)
		total += 1 + n
	}
	return out, nil
}

func (r *replayReadState) paginateResolvedEvents(
	rows []ledger.EventRecord,
	fetched int,
	moreAfterFetch bool,
	items map[ledger.ItemID]ledger.Item,
	names map[session.SessionID]string,
) (wireSlice[replayEvent], []ledger.EventRecord, *replayEventCursor, error) {
	views := make(wireSlice[replayEvent], 0, len(rows))
	included := make([]ledger.EventRecord, 0, len(rows))
	if len(rows) == 0 {
		return views, included, nil, nil
	}
	size := 2
	for i, row := range rows {
		item, itemOK := items[row.Item]
		var itemWire itemView
		if itemOK {
			view, itemErr := r.itemView(item)
			if itemErr != nil {
				return nil, nil, nil, itemErr
			}
			itemWire = view
		}
		by := ""
		byOK := false
		if row.By == 0 {
			by = dataServiceName
			byOK = true
		} else if name, ok := names[row.By]; ok {
			by = name
			byOK = true
		}
		causeItems, err := r.causeItemViews(row, items)
		if err != nil {
			return nil, nil, nil, err
		}
		view := replayEventView(row, itemWire, causeItems, by)
		raw, err := json.Marshal(view)
		if err != nil {
			return nil, nil, nil, err
		}
		if i == 0 {
			if !itemOK {
				return nil, nil, nil, fmt.Errorf("dashboard: item %d is missing", row.Item)
			}
			if !byOK {
				return nil, nil, nil, fmt.Errorf("dashboard: session %d has no name", row.By)
			}
			views = append(views, view)
			included = append(included, row)
			size += len(raw)
			if size > replayMaxPageBytes {
				break
			}
			continue
		}
		add := 1 + len(raw)
		if len(views) >= replayMaxEvents || size+add > replayMaxPageBytes {
			break
		}
		if !itemOK {
			return nil, nil, nil, fmt.Errorf("dashboard: item %d is missing", row.Item)
		}
		if !byOK {
			return nil, nil, nil, fmt.Errorf("dashboard: session %d has no name", row.By)
		}
		views = append(views, view)
		included = append(included, row)
		size += add
	}
	hasMore := len(included) < fetched || (len(included) == fetched && moreAfterFetch)
	var next *replayEventCursor
	if hasMore && len(included) > 0 {
		last := included[len(included)-1]
		next = &replayEventCursor{
			DisplayAt: clock.Local(replayParseEventDisplay(last)),
			ID:        last.ID,
		}
	}
	return views, included, next, nil
}

func (r *replayReadState) buildItemEntries(unionIDs []ledger.ItemID, items map[ledger.ItemID]ledger.Item) (wireSlice[replayItem], error) {
	out := make(wireSlice[replayItem], 0, len(unionIDs))
	for _, id := range unionIDs {
		item, ok := items[id]
		if !ok {
			return nil, fmt.Errorf("dashboard: item %d is missing", id)
		}
		base, err := r.itemView(item)
		if err != nil {
			return nil, err
		}
		entry := replayItem{
			ID:     base.ID,
			Kind:   base.Kind,
			Title:  base.Title,
			Issue:  base.Issue,
			Status: base.Status,
		}
		if item.Parent != 0 {
			parentItem, ok := items[item.Parent]
			if !ok {
				return nil, fmt.Errorf("dashboard: parent item %d is missing", item.Parent)
			}
			parent, err := r.itemView(parentItem)
			if err != nil {
				return nil, err
			}
			entry.Parent = &parent
		}
		out = append(out, entry)
	}
	return out, nil
}

func (r *replayReadState) buildInitial(states []ledger.ItemState, items map[ledger.ItemID]ledger.Item) (wireSlice[replayState], error) {
	out := make(wireSlice[replayState], 0, len(states))
	for _, state := range states {
		item, ok := items[state.Item]
		if !ok {
			return nil, fmt.Errorf("dashboard: item %d is missing", state.Item)
		}
		view, err := r.itemView(item)
		if err != nil {
			return nil, err
		}
		out = append(out, replayState{
			Item:   view,
			Status: string(state.Status),
			Since:  clock.Local(state.Since),
			Rework: state.Rework,
		})
	}
	return out, nil
}

func (r *replayReadState) buildWaits(waits []ledger.Wait, items map[ledger.ItemID]ledger.Item, names map[session.SessionID]string) (wireSlice[replayWait], error) {
	out := make(wireSlice[replayWait], 0, len(waits))
	for _, wait := range waits {
		item, err := r.itemPointer(items, wait.Item)
		if err != nil {
			return nil, err
		}
		waitedItem, err := r.itemPointer(items, wait.WaitedItem)
		if err != nil {
			return nil, err
		}
		startedBy, err := replayRecorderName(names, wait.StartedBy)
		if err != nil {
			return nil, err
		}
		var waitedSession *string
		if wait.WaitedSession != 0 {
			name, err := replaySessionName(names, wait.WaitedSession)
			if err != nil {
				return nil, err
			}
			waitedSession = &name
		}
		var endedBy *string
		if wait.EndedBy != 0 {
			name, err := replaySessionName(names, wait.EndedBy)
			if err != nil {
				return nil, err
			}
			endedBy = &name
		}
		var endedHow *string
		if wait.EndedHow != "" {
			value := wait.EndedHow
			endedHow = &value
		}
		out = append(out, replayWait{
			ID:              wait.ID,
			Item:            item,
			Kind:            wait.Kind,
			WaitedSession:   waitedSession,
			WaitedItem:      waitedItem,
			Reason:          wait.Reason,
			ReasonHTML:      mdtext.RenderInline(wait.Reason),
			StartedAt:       clock.Local(wait.StartedAt),
			StartedBy:       startedBy,
			StartOccurredAt: replayOptionalTime(wait.StartOccurredAt),
			EndedAt:         replayOptionalTime(wait.EndedAt),
			EndedBy:         endedBy,
			EndedHow:        endedHow,
			EndOccurredAt:   replayOptionalTime(wait.EndOccurredAt),
		})
	}
	return out, nil
}

func (r *replayReadState) buildPendings(pendings []ledger.Pending, items map[ledger.ItemID]ledger.Item, names map[session.SessionID]string) (wireSlice[replayPending], error) {
	out := make(wireSlice[replayPending], 0, len(pendings))
	for _, pending := range pendings {
		item, err := r.itemPointer(items, pending.Item)
		if err != nil {
			return nil, err
		}
		by, err := replayRecorderName(names, pending.RaisedBy)
		if err != nil {
			return nil, err
		}
		entry := replayPending{
			ID:             pending.ID,
			Item:           item,
			Kind:           pending.Kind,
			Question:       pending.Question,
			QuestionHTML:   mdtext.RenderInline(pending.Question),
			Context:        pending.Context,
			Options:        replayStrings(pending.Options),
			Recommendation: pending.Recommendation,
			By:             by,
			At:             clock.Local(pending.RaisedAt),
		}
		if !pending.ResolvedAt.IsZero() {
			resolution := pending.Resolution
			entry.Resolution = &resolution
			resolutionHTML := mdtext.RenderBlock(resolution)
			entry.ResolutionHTML = &resolutionHTML
			resolvedAt := clock.Local(pending.ResolvedAt)
			entry.ResolvedAt = &resolvedAt
			if pending.ResolvedBy != 0 {
				name, err := replaySessionName(names, pending.ResolvedBy)
				if err != nil {
					return nil, err
				}
				entry.ResolvedBy = &name
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

func (r *replayReadState) buildDecisions(
	decisions []ledger.Decision,
	corrections map[ledger.DecisionID][]ledger.DecisionCorrection,
	names map[session.SessionID]string,
) (wireSlice[replayDecision], error) {
	out := make(wireSlice[replayDecision], 0, len(decisions))
	for _, decision := range decisions {
		by, err := replayRecorderName(names, decision.By)
		if err != nil {
			return nil, err
		}
		entries := make(wireSlice[replayCorrection], 0, len(corrections[decision.ID]))
		for _, correction := range corrections[decision.ID] {
			before := correction.Before
			if before == nil {
				before = map[string]json.RawMessage{}
			}
			entries = append(entries, replayCorrection{
				At:      clock.Local(correction.At),
				By:      correction.By,
				Why:     correction.Why,
				WhyHTML: mdtext.RenderInline(correction.Why),
				Before:  before,
			})
		}
		out = append(out, replayDecision{
			ID:           decision.ID,
			Source:       decision.Source,
			Question:     decision.Question,
			QuestionHTML: mdtext.RenderInline(decision.Question),
			Options:      replayStrings(decision.Options),
			Choice:       decision.Choice,
			ChoiceHTML:   mdtext.RenderBlock(decision.Choice),
			Reason:       decision.Reason,
			ReasonHTML:   mdtext.RenderBlock(decision.Reason),
			Undo:         decision.Undo,
			By:           by,
			At:           clock.Local(decision.At),
			Corrections:  entries,
		})
	}
	return out, nil
}

func (r *replayReadState) buildAnomalies(anomalies []reconcile.AnomalyRecord, items map[ledger.ItemID]ledger.Item, names map[session.SessionID]string) (wireSlice[replayAnomaly], error) {
	out := make(wireSlice[replayAnomaly], 0, len(anomalies))
	for _, anomaly := range anomalies {
		var item *itemView
		if anomaly.Item != nil {
			view, err := r.itemPointer(items, *anomaly.Item)
			if err != nil {
				return nil, err
			}
			item = view
		}
		recipients := make(wireSlice[string], 0, len(anomaly.Recipients))
		for _, id := range anomaly.Recipients {
			if id == 0 {
				continue
			}
			name, err := replaySessionName(names, id)
			if err != nil {
				return nil, err
			}
			recipients = append(recipients, name)
		}
		entry := replayAnomaly{
			ID:                anomaly.ID,
			Kind:              anomaly.Kind,
			Item:              item,
			Text:              anomaly.Text,
			Recipients:        recipients,
			RaisedAt:          clock.Local(anomaly.RaisedAt),
			DismissedAt:       replayOptionalTime(anomaly.DismissedAt),
			DismissReason:     replayOptionalString(anomaly.DismissReason),
			DismissReasonHTML: replayInlineHTMLPointer(anomaly.DismissReason),
			ClearedAt:         replayOptionalTime(anomaly.ClearedAt),
		}
		if anomaly.DismissDecision != 0 {
			decision := anomaly.DismissDecision
			entry.DismissDecision = &decision
		}
		out = append(out, entry)
	}
	return out, nil
}

func (r *replayReadState) buildCandidates(events []ledger.EventRecord, records replayRecords, unionIDs []ledger.ItemID, items map[ledger.ItemID]ledger.Item, names map[session.SessionID]string) ([]replayCandidate, error) {
	refs := make(map[session.SessionID]struct{})
	for _, event := range events {
		replayAddSession(refs, event.By)
	}
	for _, wait := range records.waits {
		for _, id := range replayWaitCandidateIDs(wait) {
			replayAddSession(refs, id)
		}
	}
	for _, pending := range records.pendings {
		replayAddSession(refs, pending.RaisedBy)
		replayAddSession(refs, pending.ResolvedBy)
	}
	for _, decision := range records.decisions {
		replayAddSession(refs, decision.By)
	}
	for _, anomaly := range records.anomalies {
		for _, id := range anomaly.Recipients {
			replayAddSession(refs, id)
		}
	}
	for _, id := range unionIDs {
		item, ok := items[id]
		if !ok {
			return nil, fmt.Errorf("dashboard: item %d is missing", id)
		}
		replayAddSession(refs, item.Owner)
		replayAddSession(refs, item.Assignee)
	}
	out := make([]replayCandidate, 0, len(refs))
	for id := range refs {
		name, ok := names[id]
		if !ok {
			return nil, fmt.Errorf("dashboard: session %d has no name", id)
		}
		out = append(out, replayCandidate{id: id, name: name})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].name != out[j].name {
			return out[i].name < out[j].name
		}
		return out[i].id < out[j].id
	})
	return out, nil
}

func replayWaitCandidateIDs(wait ledger.Wait) []session.SessionID {
	if wait.EndedHow == "service" && wait.EndedBy == 0 {
		return []session.SessionID{wait.StartedBy}
	}
	ids := []session.SessionID{wait.StartedBy}
	if wait.EndedBy != 0 {
		ids = append(ids, wait.EndedBy)
	}
	return ids
}

func (r *replayReadState) buildSessionsPage(candidates []replayCandidate, afterName string, bucketSeconds int, rawSince time.Time) (wireSlice[replaySession], *string, error) {
	start := 0
	if afterName != "" {
		start = sort.Search(len(candidates), func(i int) bool {
			return candidates[i].name >= afterName
		})
	}
	if start >= len(candidates) {
		return make(wireSlice[replaySession], 0), nil, nil
	}
	end := start + replayMaxSessions
	if end > len(candidates) {
		end = len(candidates)
	}
	window := candidates[start:end]
	allowedDays, dailyFrom, dailyTo, haveDays := r.sessionDays(rawSince)
	var dailyBySession map[session.SessionID][]telemetry.DaySummary
	if haveDays {
		dailyIDs := make([]session.SessionID, len(window))
		for i, candidate := range window {
			dailyIDs[i] = candidate.id
		}
		sort.Slice(dailyIDs, func(i, j int) bool { return dailyIDs[i] < dailyIDs[j] })
		var err error
		dailyBySession, err = r.reader.telemetry.Daily(r.tx, dailyIDs, dailyFrom, dailyTo)
		if err != nil {
			return nil, nil, err
		}
	}
	bucketFrom := r.from
	if rawSince.After(bucketFrom) {
		bucketFrom = rawSince
	}
	bucketActive := !rawSince.IsZero() && bucketFrom.Before(r.to)

	included := make(wireSlice[replaySession], 0, len(window))
	size := 2
	for _, candidate := range window {
		// Read telemetry for each candidate before checking whether it fits, so
		// the candidate that hits the page limit is encoded as a boundary probe
		// and candidates after it are not read.
		if len(included) > 0 && (len(included) >= replayMaxSessions || size >= replayMaxPageBytes) {
			break
		}
		var bucketsBySession map[session.SessionID][]telemetry.Bucket
		if bucketActive {
			var err error
			bucketsBySession, err = r.reader.telemetry.BucketsWithRawSince(
				r.tx,
				[]session.SessionID{candidate.id},
				bucketFrom,
				r.to,
				time.Duration(bucketSeconds)*time.Second,
				rawSince,
			)
			if err != nil {
				return nil, nil, err
			}
		}
		buckets := make(wireSlice[replayBucket], 0)
		for _, bucket := range bucketsBySession[candidate.id] {
			buckets = append(buckets, replayBucket{
				Start:         clock.Local(bucket.Start),
				ActiveSeconds: bucket.ActiveSeconds,
				Requests:      bucket.Requests,
				Errors:        bucket.Errors,
				ToolCalls:     bucket.ToolCalls,
				ToolFailures:  bucket.ToolFailures,
				Compactions:   bucket.Compactions,
				Subagents:     bucket.Subagents,
				Tokens:        replayTokensView(bucket.Tokens),
			})
		}
		days := make(wireSlice[replayDay], 0)
		if haveDays {
			list := make([]telemetry.DaySummary, 0, len(dailyBySession[candidate.id]))
			for _, day := range dailyBySession[candidate.id] {
				if _, ok := allowedDays[day.Day]; !ok {
					continue
				}
				list = append(list, day)
			}
			sort.SliceStable(list, func(i, j int) bool { return list[i].Day < list[j].Day })
			for _, day := range list {
				days = append(days, replayDay{
					Day:           day.Day,
					ActiveSeconds: day.ActiveSeconds,
					Requests:      day.Requests,
					Errors:        day.Errors,
					ToolCalls:     day.ToolCalls,
					ToolFailures:  day.ToolFailures,
					Compactions:   day.Compactions,
					Subagents:     day.Subagents,
					Tokens:        replayTokensView(day.Tokens),
				})
			}
		}
		view := replaySession{Session: candidate.name, Buckets: buckets, Days: days}
		raw, err := encodeReplaySession(view)
		if err != nil {
			return nil, nil, err
		}
		view.raw = raw
		if len(included) == 0 {
			included = append(included, view)
			size += len(raw)
			continue
		}
		if len(included) >= replayMaxSessions || size+1+len(raw) > replayMaxPageBytes {
			break
		}
		included = append(included, view)
		size += 1 + len(raw)
	}
	var next *string
	if start+len(included) < len(candidates) {
		name := candidates[start+len(included)].name
		next = &name
	}
	return included, next, nil
}

func (r *replayReadState) sessionDays(rawSince time.Time) (map[telemetry.Day]struct{}, telemetry.Day, telemetry.Day, bool) {
	first := r.localDay(r.from)
	last := r.localDay(r.to.Add(-time.Nanosecond))
	if !rawSince.IsZero() {
		beforeRaw := r.localDay(rawSince).AddDate(0, 0, -1)
		if beforeRaw.Before(last) {
			last = beforeRaw
		}
	}
	allowed := make(map[telemetry.Day]struct{})
	if last.Before(first) {
		return allowed, "", "", false
	}
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		allowed[replayDayString(day)] = struct{}{}
	}
	if len(allowed) == 0 {
		return allowed, "", "", false
	}
	return allowed, replayDayString(first), replayDayString(last), true
}

func (r *replayReadState) readDrops() (wireSlice[replayDrop], error) {
	first := r.localDay(r.from)
	last := r.localDay(r.to.Add(-time.Nanosecond))
	drops, err := r.reader.telemetry.Drops(r.tx, replayDayString(first), replayDayString(last))
	if err != nil {
		return nil, err
	}
	out := make(wireSlice[replayDrop], 0, len(drops))
	for _, drop := range drops {
		out = append(out, replayDrop{Day: drop.Day, Reason: drop.Reason, Count: drop.Count})
	}
	return out, nil
}

func (r *replayReadState) itemView(item ledger.Item) (itemView, error) {
	name, ok := r.projectNames[item.Project]
	if !ok || name == "" {
		return itemView{}, fmt.Errorf("dashboard: project %d has no name", item.Project)
	}
	var issue *string
	if item.Issue != 0 {
		value := fmt.Sprintf("%s#%d", name, item.Issue)
		issue = &value
	}
	return itemView{
		ID:     item.ID,
		Kind:   item.Kind,
		Title:  item.Title,
		Issue:  issue,
		Status: item.Status.Label(),
	}, nil
}

func (r *replayReadState) itemPointer(items map[ledger.ItemID]ledger.Item, id ledger.ItemID) (*itemView, error) {
	if id == 0 {
		return nil, nil
	}
	item, ok := items[id]
	if !ok {
		return nil, fmt.Errorf("dashboard: item %d is missing", id)
	}
	view, err := r.itemView(item)
	if err != nil {
		return nil, err
	}
	return &view, nil
}

func (r *replayReadState) loadItemsAvailable(ids []ledger.ItemID) (map[ledger.ItemID]ledger.Item, error) {
	set := make(map[ledger.ItemID]struct{}, len(ids))
	for _, id := range ids {
		if id != 0 {
			set[id] = struct{}{}
		}
	}
	out := make(map[ledger.ItemID]ledger.Item, len(set))
	if len(set) == 0 {
		return out, nil
	}
	list := make([]ledger.ItemID, 0, len(set))
	for id := range set {
		list = append(list, id)
	}
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	loaded, err := r.reader.ledger.GetMany(r.tx, list)
	if err == nil {
		for _, id := range list {
			if item, ok := loaded[id]; ok {
				out[id] = item
			}
		}
		return out, nil
	}
	if code, ok := apperr.CodeOf(err); !ok || code != apperr.NotFound {
		return nil, err
	}
	for _, id := range list {
		single, singleErr := r.reader.ledger.GetMany(r.tx, []ledger.ItemID{id})
		if singleErr != nil {
			if code, ok := apperr.CodeOf(singleErr); ok && code == apperr.NotFound {
				continue
			}
			return nil, singleErr
		}
		if item, ok := single[id]; ok {
			out[id] = item
		}
	}
	return out, nil
}

func (r *replayReadState) loadMissingParents(unionIDs []ledger.ItemID, items map[ledger.ItemID]ledger.Item) error {
	missing := make(map[ledger.ItemID]struct{})
	for _, id := range unionIDs {
		item, ok := items[id]
		if !ok {
			return fmt.Errorf("dashboard: item %d is missing", id)
		}
		if item.Parent != 0 {
			if _, ok := items[item.Parent]; !ok {
				missing[item.Parent] = struct{}{}
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	list := make([]ledger.ItemID, 0, len(missing))
	for id := range missing {
		list = append(list, id)
	}
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	loaded, err := r.reader.ledger.GetMany(r.tx, list)
	if err != nil {
		return err
	}
	for _, id := range list {
		item, ok := loaded[id]
		if !ok {
			return fmt.Errorf("dashboard: parent item %d is missing", id)
		}
		items[id] = item
	}
	return nil
}

func (r *replayReadState) resolveSessionNamesAvailable(ids []session.SessionID) (map[session.SessionID]string, error) {
	out := make(map[session.SessionID]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	names, err := r.reader.session.Names(r.tx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if name, ok := names[id]; ok {
			out[id] = name
		}
	}
	return out, nil
}

func replayItemIDs(events []ledger.EventRecord, states []ledger.ItemState, waits []ledger.Wait, pendings []ledger.Pending, decisions []ledger.Decision, anomalies []reconcile.AnomalyRecord) []ledger.ItemID {
	set := make(map[ledger.ItemID]struct{})
	add := func(id ledger.ItemID) {
		if id != 0 {
			set[id] = struct{}{}
		}
	}
	for _, event := range events {
		add(event.Item)
	}
	for _, state := range states {
		add(state.Item)
	}
	for _, wait := range waits {
		add(wait.Item)
		add(wait.WaitedItem)
	}
	for _, pending := range pendings {
		add(pending.Item)
	}
	for _, decision := range decisions {
		add(decision.Item)
	}
	for _, anomaly := range anomalies {
		if anomaly.Item != nil {
			add(*anomaly.Item)
		}
	}
	out := make([]ledger.ItemID, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func replayAddSession(set map[session.SessionID]struct{}, id session.SessionID) {
	if id != 0 {
		set[id] = struct{}{}
	}
}

func replaySessionIDs(set map[session.SessionID]struct{}) []session.SessionID {
	out := make([]session.SessionID, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func replayRecorderName(names map[session.SessionID]string, id session.SessionID) (string, error) {
	if id == 0 {
		return dataServiceName, nil
	}
	name, ok := names[id]
	if !ok {
		return "", fmt.Errorf("dashboard: session %d has no name", id)
	}
	return name, nil
}

func replaySessionName(names map[session.SessionID]string, id session.SessionID) (string, error) {
	name, ok := names[id]
	if !ok {
		return "", fmt.Errorf("dashboard: session %d has no name", id)
	}
	return name, nil
}

func replayOptionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	value := clock.Local(t)
	return &value
}

func replayOptionalString(value string) *string {
	if value == "" {
		return nil
	}
	out := value
	return &out
}

func replayInlineHTMLPointer(value string) *string {
	if value == "" {
		return nil
	}
	out := mdtext.RenderInline(value)
	return &out
}

func replayStrings(values []string) wireSlice[string] {
	out := make(wireSlice[string], 0, len(values))
	out = append(out, values...)
	return out
}

func replayGapViews(spans []ledger.Span) wireSlice[replayGap] {
	out := make(wireSlice[replayGap], 0, len(spans))
	for _, span := range spans {
		out = append(out, replayGap{From: clock.Local(span.From), To: clock.Local(span.To)})
	}
	return out
}

func (r *replayReadState) localDay(t time.Time) time.Time {
	return replayLocalDay(t, r.reader.loc)
}

func replayLocalDay(t time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

func replayDayString(t time.Time) telemetry.Day {
	return telemetry.Day(t.Format("2006-01-02"))
}
