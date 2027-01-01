package telemetry

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/session"
)

var errNoTransaction = errors.New("telemetry: StoreBatch requires a caller transaction")

type dayKey struct {
	SessionID session.SessionID
	Day       string
}

type tokenKey struct {
	SessionID session.SessionID
	Day       string
	Model     string
	Type      string
}

type toolKey struct {
	SessionID session.SessionID
	Day       string
	ToolName  string
}

type dropKey struct {
	Day    string
	Reason string
}

type runState struct {
	id            RunID
	sessionID     session.SessionID
	first         time.Time
	last          time.Time
	inserted      bool
	insertedFirst time.Time
	insertedLast  time.Time
}

type dailyDelta struct {
	firstAt              time.Time
	lastAt               time.Time
	starts               int64
	activeUserSeconds    float64
	activeCLISeconds     float64
	apiRequests          int64
	apiErrors            int64
	apiRefusals          int64
	apiRetriesExhausted  int64
	toolCalls            int64
	toolFailures         int64
	permissionAccepts    int64
	permissionRejects    int64
	linesAdded           int64
	linesRemoved         int64
	commits              int64
	pullRequests         int64
	compactions          int64
	compactionPreTokens  int64
	compactionPostTokens int64
	subagents            int64
	subagentDurationMS   float64
	prompts              int64
	promptLength         int64
}

type toolDelta struct {
	calls      int64
	failures   int64
	durationMS float64
}

// StoreBatch stores one write round inside tx and never begins or commits a
// transaction. It creates a run for every session key absent from cached,
// inserts raw events and points without counting duplicates, records known
// agents for inserted events, resolves and aggregates request token
// attribution, updates run and session last-received times, daily summaries and
// the replay minute totals in telemetry_minutes only for inserted records, and
// adds drop counts. Points whose value is NaN or infinite are skipped
// individually. NewRuns holds runs created in tx so the caller can add them to
// its cache after tx commits.
func StoreBatch(tx *gorm.DB, batch Batch, cached map[string]RunID) (WriteResult, error) {
	if err := requireTransaction(tx); err != nil {
		return WriteResult{}, err
	}

	keySessions := make(map[string]session.SessionID)
	keyFirstReceived := make(map[string]time.Time)
	keyOrder := make([]string, 0)
	addKey := func(key string, sid session.SessionID, receivedAt time.Time) error {
		if key == "" {
			return errors.New("telemetry: record has empty session key")
		}
		if sid == 0 {
			return fmt.Errorf("telemetry: record for key %q has zero session ID", key)
		}
		if existing, ok := keySessions[key]; ok {
			if existing != sid {
				return fmt.Errorf("telemetry: key %q used for sessions %d and %d", key, existing, sid)
			}
			return nil
		}
		keySessions[key] = sid
		keyFirstReceived[key] = normalizeTime(receivedAt)
		keyOrder = append(keyOrder, key)
		return nil
	}

	eventAttrs := make([]map[string]any, len(batch.Events))
	for i, ev := range batch.Events {
		if err := addKey(ev.Key, ev.SessionID, ev.ReceivedAt); err != nil {
			return WriteResult{}, err
		}
		attrs, err := decodeAttrs(ev.Attrs)
		if err != nil {
			return WriteResult{}, fmt.Errorf("telemetry: event %d attrs: %w", i, err)
		}
		eventAttrs[i] = attrs
	}
	pointAttrs := make([]map[string]any, len(batch.Points))
	for i, point := range batch.Points {
		if !isFinite(point.Value) {
			continue
		}
		if err := addKey(point.Key, point.SessionID, point.ReceivedAt); err != nil {
			return WriteResult{}, err
		}
		if point.AttrsHash == "" {
			return WriteResult{}, fmt.Errorf("telemetry: point %d has empty attrs hash", i)
		}
		attrs, err := decodeAttrs(point.Attrs)
		if err != nil {
			return WriteResult{}, fmt.Errorf("telemetry: point %d attrs: %w", i, err)
		}
		pointAttrs[i] = attrs
	}

	dropDeltas := make(map[dropKey]int64)
	for _, drop := range batch.Drops {
		if drop.Records < 0 {
			return WriteResult{}, fmt.Errorf("telemetry: drop count for %q is negative", drop.Reason)
		}
		if drop.Records == 0 {
			continue
		}
		if drop.Reason == "" {
			return WriteResult{}, errors.New("telemetry: drop count has empty reason")
		}
		key := dropKey{Day: localDay(normalizeTime(drop.At)), Reason: drop.Reason}
		dropDeltas[key] += int64(drop.Records)
	}

	cachedIDs := make([]RunID, 0, len(keyOrder))
	seenCached := make(map[RunID]struct{}, len(keyOrder))
	for _, key := range keyOrder {
		id := cached[key]
		if id == 0 {
			continue
		}
		if _, ok := seenCached[id]; ok {
			continue
		}
		seenCached[id] = struct{}{}
		cachedIDs = append(cachedIDs, id)
	}
	existingRuns, err := loadRunsByID(tx, cachedIDs)
	if err != nil {
		return WriteResult{}, err
	}

	runs := make(map[string]*runState, len(keyOrder))
	newRuns := make(map[string]RunID)
	for _, key := range keyOrder {
		sid := keySessions[key]
		if id := cached[key]; id != 0 {
			if row, ok := existingRuns[id]; ok && row.SessionID == sid {
				runs[key] = &runState{
					id:        row.ID,
					sessionID: sid,
					first:     row.FirstReceivedAt,
					last:      row.LastReceivedAt,
				}
				continue
			}
		}
		initial := keyFirstReceived[key]
		var rawID int64
		if err := tx.Raw(
			`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at) VALUES (?, ?, ?) RETURNING id`,
			int64(sid), initial, initial,
		).Scan(&rawID).Error; err != nil {
			return WriteResult{}, fmt.Errorf("telemetry: creating run: %w", err)
		}
		if rawID == 0 {
			return WriteResult{}, errors.New("telemetry: created run has no id")
		}
		runID := RunID(rawID)
		runs[key] = &runState{id: runID, sessionID: sid, first: initial, last: initial}
		newRuns[key] = runID
	}

	dayDeltas := make(map[dayKey]*dailyDelta)
	minuteDeltas := make(map[minuteKey]*minuteDelta)
	tokenDeltas := make(map[tokenKey]int64)
	toolDeltas := make(map[toolKey]*toolDelta)
	sessionMax := make(map[session.SessionID]time.Time)
	sessionOrder := make([]session.SessionID, 0)
	noteSession := func(sid session.SessionID, receivedAt time.Time) {
		if old, ok := sessionMax[sid]; !ok {
			sessionMax[sid] = receivedAt
			sessionOrder = append(sessionOrder, sid)
		} else if receivedAt.After(old) {
			sessionMax[sid] = receivedAt
		}
	}
	markInserted := func(rs *runState, receivedAt time.Time) {
		if !rs.inserted {
			rs.inserted = true
			rs.insertedFirst = receivedAt
			rs.insertedLast = receivedAt
			return
		}
		if receivedAt.Before(rs.insertedFirst) {
			rs.insertedFirst = receivedAt
		}
		if receivedAt.After(rs.insertedLast) {
			rs.insertedLast = receivedAt
		}
	}

	result := WriteResult{NewRuns: newRuns}
	for i, ev := range batch.Events {
		rs := runs[ev.Key]
		at := normalizeTime(ev.At)
		receivedAt := normalizeTime(ev.ReceivedAt)
		attrs := eventAttrs[i]
		agentID := attrString(attrs, "agent_id")
		workflowRunID := attrString(attrs, "workflow.run_id")
		res := tx.Exec(
			`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs, agent_id, workflow_run_id)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (run_id, sequence) DO NOTHING`,
			int64(rs.id), int64(ev.SessionID), ev.Name, ev.Sequence, at, receivedAt, ev.Attrs, agentID, workflowRunID,
		)
		if res.Error != nil {
			return WriteResult{}, fmt.Errorf("telemetry: inserting event: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			continue
		}
		result.InsertedEvents++
		markInserted(rs, receivedAt)
		noteSession(ev.SessionID, receivedAt)
		day := localDay(at)
		if err := storeAgent(tx, rs.id, attrs); err != nil {
			return WriteResult{}, err
		}
		delta := dayDeltaFor(dayDeltas, dayKey{SessionID: ev.SessionID, Day: day}, at)
		addEventSummary(delta, ev.Name, attrs, toolDeltas, ev.SessionID, day)
		minuteDeltaFor(minuteDeltas, ev.SessionID, at).addEvent(ev.Name, attrs)
		if ev.Name == "api_request" {
			attr, err := resolveAttribution(batch.Links, func(runID RunID, lookupAgentID string) (agentRefs, bool, error) {
				return lookupAgent(tx, runID, lookupAgentID)
			}, rs.id, agentID, workflowRunID)
			if err != nil {
				return WriteResult{}, fmt.Errorf("telemetry: resolving event %d attribution: %w", ev.Sequence, err)
			}
			if err := tx.Exec(
				`UPDATE telemetry_events SET attributed = ?, link_id = ? WHERE run_id = ? AND sequence = ?`,
				attr.attributed, int64(attr.linkID), int64(rs.id), ev.Sequence,
			).Error; err != nil {
				return WriteResult{}, fmt.Errorf("telemetry: updating event attribution: %w", err)
			}
			if err := applyAttributionDelta(tx, ev.SessionID, day, attribution{}, attr, requestTokens(attrs)); err != nil {
				return WriteResult{}, err
			}
		}
	}

	for i, point := range batch.Points {
		if !isFinite(point.Value) {
			continue
		}
		rs := runs[point.Key]
		startAt := normalizeTime(point.StartAt)
		at := normalizeTime(point.At)
		receivedAt := normalizeTime(point.ReceivedAt)
		res := tx.Exec(
			`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (run_id, metric, attrs_hash, start_at, at) DO NOTHING`,
			int64(rs.id), int64(point.SessionID), point.Metric, startAt, at, point.Value, point.Attrs, point.AttrsHash,
		)
		if res.Error != nil {
			return WriteResult{}, fmt.Errorf("telemetry: inserting point: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			continue
		}
		result.InsertedPoints++
		markInserted(rs, receivedAt)
		noteSession(point.SessionID, receivedAt)
		day := localDay(at)
		delta := dayDeltaFor(dayDeltas, dayKey{SessionID: point.SessionID, Day: day}, at)
		addPointSummary(delta, point, pointAttrs[i], tokenDeltas, point.SessionID, day)
		minuteDeltaFor(minuteDeltas, point.SessionID, at).addPoint(point.Metric, point.Value)
	}

	for _, key := range keyOrder {
		rs := runs[key]
		if !rs.inserted {
			continue
		}
		first, last := rs.first, rs.last
		if rs.insertedFirst.Before(first) {
			first = rs.insertedFirst
		}
		if rs.insertedLast.After(last) {
			last = rs.insertedLast
		}
		if err := tx.Exec(
			`UPDATE telemetry_runs SET first_received_at = ?, last_received_at = ? WHERE id = ?`,
			first, last, int64(rs.id),
		).Error; err != nil {
			return WriteResult{}, fmt.Errorf("telemetry: updating run %d: %w", rs.id, err)
		}
	}

	if err := storeSessions(tx, sessionOrder, sessionMax); err != nil {
		return WriteResult{}, err
	}
	if err := storeDaily(tx, dayDeltas); err != nil {
		return WriteResult{}, err
	}
	if err := storeMinutes(tx, minuteDeltas); err != nil {
		return WriteResult{}, err
	}
	if err := storeTokens(tx, tokenDeltas); err != nil {
		return WriteResult{}, err
	}
	if err := storeTools(tx, toolDeltas); err != nil {
		return WriteResult{}, err
	}
	if err := storeDrops(tx, dropDeltas); err != nil {
		return WriteResult{}, err
	}
	return result, nil
}

func lookupAgent(tx *gorm.DB, runID RunID, agentID string) (agentRefs, bool, error) {
	rows := make([]agentRow, 0, 1)
	if err := tx.Table("telemetry_agents").
		Where("run_id = ? AND agent_id = ?", int64(runID), agentID).
		Limit(1).Find(&rows).Error; err != nil {
		return agentRefs{}, false, fmt.Errorf("telemetry: loading agent %q: %w", agentID, err)
	}
	if len(rows) == 0 {
		return agentRefs{}, false, nil
	}
	return agentRefs{parentAgentID: rows[0].ParentAgentID, workflowRunID: rows[0].WorkflowRunID}, true, nil
}

func storeAgent(tx *gorm.DB, runID RunID, attrs map[string]any) error {
	agentID := attrString(attrs, "agent_id")
	if agentID == "" {
		return nil
	}
	parentAgentID := attrString(attrs, "parent_agent_id")
	workflowRunID := attrString(attrs, "workflow.run_id")
	if err := tx.Exec(
		`INSERT INTO telemetry_agents (run_id, agent_id, parent_agent_id, workflow_run_id)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT (run_id, agent_id) DO UPDATE SET
			parent_agent_id = CASE WHEN excluded.parent_agent_id != '' THEN excluded.parent_agent_id ELSE parent_agent_id END,
			workflow_run_id = CASE WHEN excluded.workflow_run_id != '' THEN excluded.workflow_run_id ELSE workflow_run_id END`,
		int64(runID), agentID, parentAgentID, workflowRunID,
	).Error; err != nil {
		return fmt.Errorf("telemetry: storing agent %q: %w", agentID, err)
	}
	return nil
}

func requireTransaction(tx *gorm.DB) error {
	if tx == nil || tx.Statement == nil || tx.Statement.ConnPool == nil {
		return errNoTransaction
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return errNoTransaction
	}
	return nil
}

func decodeAttrs(raw string) (map[string]any, error) {
	var attrs map[string]any
	if err := json.Unmarshal([]byte(raw), &attrs); err != nil {
		return nil, err
	}
	if attrs == nil {
		return nil, errors.New("attributes are not a JSON object")
	}
	return attrs, nil
}

func dayDeltaFor(m map[dayKey]*dailyDelta, key dayKey, at time.Time) *dailyDelta {
	delta, ok := m[key]
	if !ok {
		delta = &dailyDelta{firstAt: at, lastAt: at}
		m[key] = delta
		return delta
	}
	if at.Before(delta.firstAt) {
		delta.firstAt = at
	}
	if at.After(delta.lastAt) {
		delta.lastAt = at
	}
	return delta
}

func addEventSummary(delta *dailyDelta, name string, attrs map[string]any, tools map[toolKey]*toolDelta, sessionID session.SessionID, day string) {
	switch name {
	case "user_prompt":
		delta.prompts++
		delta.promptLength = addInt64Saturating(delta.promptLength, attrInt(attrs, "prompt_length"))
	case "api_request":
		delta.apiRequests++
	case "api_error":
		delta.apiErrors++
	case "api_refusal":
		delta.apiRefusals++
	case "api_retries_exhausted":
		delta.apiRetriesExhausted++
	case "tool_result":
		delta.toolCalls++
		toolName := attrString(attrs, "tool_name")
		key := toolKey{SessionID: sessionID, Day: day, ToolName: toolName}
		tool, ok := tools[key]
		if !ok {
			tool = &toolDelta{}
			tools[key] = tool
		}
		tool.calls++
		tool.durationMS += attrFloat(attrs, "duration_ms")
		if success, ok := attrSuccess(attrs, "success"); ok && !success {
			delta.toolFailures++
			tool.failures++
		}
	case "tool_decision":
		switch attrString(attrs, "decision") {
		case "accept":
			delta.permissionAccepts++
		case "reject":
			delta.permissionRejects++
		}
	case "compaction":
		delta.compactions++
		delta.compactionPreTokens = addInt64Saturating(delta.compactionPreTokens, attrInt(attrs, "pre_tokens"))
		delta.compactionPostTokens = addInt64Saturating(delta.compactionPostTokens, attrInt(attrs, "post_tokens"))
	case "subagent_completed":
		delta.subagents++
		delta.subagentDurationMS += attrFloat(attrs, "duration_ms")
	}
}

func addPointSummary(delta *dailyDelta, point BatchPoint, attrs map[string]any, tokens map[tokenKey]int64, sessionID session.SessionID, day string) {
	switch point.Metric {
	case "claude_code.session.count":
		delta.starts += metricCount(point.Value)
	case "claude_code.lines_of_code.count":
		switch attrString(attrs, "type") {
		case "added":
			delta.linesAdded += metricCount(point.Value)
		case "removed":
			delta.linesRemoved += metricCount(point.Value)
		}
	case "claude_code.pull_request.count":
		delta.pullRequests += metricCount(point.Value)
	case "claude_code.commit.count":
		delta.commits += metricCount(point.Value)
	case "claude_code.token.usage":
		key := tokenKey{
			SessionID: sessionID,
			Day:       day,
			Model:     attrString(attrs, "model"),
			Type:      attrString(attrs, "type"),
		}
		tokens[key] += metricCount(point.Value)
	case "claude_code.active_time.total":
		switch attrString(attrs, "type") {
		case "user":
			delta.activeUserSeconds += point.Value
		case "cli":
			delta.activeCLISeconds += point.Value
		}
	}
}

func storeSessions(tx *gorm.DB, order []session.SessionID, latest map[session.SessionID]time.Time) error {
	if len(order) == 0 {
		return nil
	}
	rawIDs := make([]int64, len(order))
	for i, id := range order {
		rawIDs[i] = int64(id)
	}
	existingRows := make([]telemetrySessionRow, 0, len(order))
	if err := tx.Table("telemetry_sessions").Where("session_id IN ?", rawIDs).Find(&existingRows).Error; err != nil {
		return fmt.Errorf("telemetry: loading sessions: %w", err)
	}
	existing := make(map[session.SessionID]time.Time, len(existingRows))
	for _, row := range existingRows {
		existing[row.SessionID] = normalizeTime(row.LastReceivedAt)
	}
	for _, id := range order {
		last := latest[id]
		if old, ok := existing[id]; ok && old.After(last) {
			last = old
		}
		if err := tx.Exec(
			`INSERT INTO telemetry_sessions (session_id, last_received_at) VALUES (?, ?)
			 ON CONFLICT (session_id) DO UPDATE SET last_received_at = excluded.last_received_at`,
			int64(id), last,
		).Error; err != nil {
			return fmt.Errorf("telemetry: updating session %d: %w", id, err)
		}
	}
	return nil
}

func storeDaily(tx *gorm.DB, deltas map[dayKey]*dailyDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	rawIDs, days := dayLookupKeys(deltas)
	existingRows := make([]dailyRow, 0, len(deltas))
	if err := tx.Table("telemetry_daily").Where("session_id IN ? AND day IN ?", rawIDs, days).Find(&existingRows).Error; err != nil {
		return fmt.Errorf("telemetry: loading daily summaries: %w", err)
	}
	existing := make(map[dayKey]dailyRow, len(existingRows))
	for _, row := range existingRows {
		row.FirstAt = normalizeTime(row.FirstAt)
		row.LastAt = normalizeTime(row.LastAt)
		existing[dayKey{SessionID: row.SessionID, Day: row.Day}] = row
	}
	for key, delta := range deltas {
		row := existing[key]
		row.SessionID = key.SessionID
		row.Day = key.Day
		if row.FirstAt.IsZero() || delta.firstAt.Before(row.FirstAt) {
			row.FirstAt = delta.firstAt
		}
		if row.LastAt.IsZero() || delta.lastAt.After(row.LastAt) {
			row.LastAt = delta.lastAt
		}
		row.Starts += delta.starts
		row.ActiveUserSeconds += delta.activeUserSeconds
		row.ActiveCLISeconds += delta.activeCLISeconds
		row.APIRequests += delta.apiRequests
		row.APIErrors += delta.apiErrors
		row.APIRefusals += delta.apiRefusals
		row.APIRetriesExhausted += delta.apiRetriesExhausted
		row.ToolCalls += delta.toolCalls
		row.ToolFailures += delta.toolFailures
		row.PermissionAccepts += delta.permissionAccepts
		row.PermissionRejects += delta.permissionRejects
		row.LinesAdded += delta.linesAdded
		row.LinesRemoved += delta.linesRemoved
		row.Commits += delta.commits
		row.PullRequests += delta.pullRequests
		row.Compactions += delta.compactions
		row.CompactionPreTokens = addInt64Saturating(row.CompactionPreTokens, delta.compactionPreTokens)
		row.CompactionPostTokens = addInt64Saturating(row.CompactionPostTokens, delta.compactionPostTokens)
		row.Subagents += delta.subagents
		row.SubagentDurationMS += delta.subagentDurationMS
		row.Prompts += delta.prompts
		row.PromptLength = addInt64Saturating(row.PromptLength, delta.promptLength)
		if err := tx.Exec(
			`INSERT INTO telemetry_daily (
				session_id, day, first_at, last_at, starts, active_user_seconds, active_cli_seconds,
				api_requests, api_errors, api_refusals, api_retries_exhausted, tool_calls, tool_failures,
				permission_accepts, permission_rejects, lines_added, lines_removed, commits, pull_requests,
				compactions, compaction_pre_tokens, compaction_post_tokens, subagents, subagent_duration_ms,
				prompts, prompt_length
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (session_id, day) DO UPDATE SET
				first_at = excluded.first_at, last_at = excluded.last_at, starts = excluded.starts,
				active_user_seconds = excluded.active_user_seconds, active_cli_seconds = excluded.active_cli_seconds,
				api_requests = excluded.api_requests, api_errors = excluded.api_errors,
				api_refusals = excluded.api_refusals, api_retries_exhausted = excluded.api_retries_exhausted,
				tool_calls = excluded.tool_calls, tool_failures = excluded.tool_failures,
				permission_accepts = excluded.permission_accepts, permission_rejects = excluded.permission_rejects,
				lines_added = excluded.lines_added, lines_removed = excluded.lines_removed,
				commits = excluded.commits, pull_requests = excluded.pull_requests,
				compactions = excluded.compactions, compaction_pre_tokens = excluded.compaction_pre_tokens,
				compaction_post_tokens = excluded.compaction_post_tokens, subagents = excluded.subagents,
				subagent_duration_ms = excluded.subagent_duration_ms, prompts = excluded.prompts,
				prompt_length = excluded.prompt_length`,
			int64(row.SessionID), row.Day, row.FirstAt, row.LastAt, row.Starts, row.ActiveUserSeconds,
			row.ActiveCLISeconds, row.APIRequests, row.APIErrors, row.APIRefusals, row.APIRetriesExhausted,
			row.ToolCalls, row.ToolFailures, row.PermissionAccepts, row.PermissionRejects, row.LinesAdded,
			row.LinesRemoved, row.Commits, row.PullRequests, row.Compactions, row.CompactionPreTokens,
			row.CompactionPostTokens, row.Subagents, row.SubagentDurationMS, row.Prompts, row.PromptLength,
		).Error; err != nil {
			return fmt.Errorf("telemetry: updating daily summary: %w", err)
		}
	}
	return nil
}

func storeTokens(tx *gorm.DB, deltas map[tokenKey]int64) error {
	if len(deltas) == 0 {
		return nil
	}
	seenSessions := make(map[session.SessionID]struct{})
	seenDays := make(map[string]struct{})
	rawIDs := make([]int64, 0)
	days := make([]string, 0)
	for key := range deltas {
		if _, ok := seenSessions[key.SessionID]; !ok {
			seenSessions[key.SessionID] = struct{}{}
			rawIDs = append(rawIDs, int64(key.SessionID))
		}
		if _, ok := seenDays[key.Day]; !ok {
			seenDays[key.Day] = struct{}{}
			days = append(days, key.Day)
		}
	}
	existingRows := make([]dailyTokenRow, 0)
	if err := tx.Table("telemetry_daily_tokens").Where("session_id IN ? AND day IN ?", rawIDs, days).Find(&existingRows).Error; err != nil {
		return fmt.Errorf("telemetry: loading token summaries: %w", err)
	}
	existing := make(map[tokenKey]int64, len(existingRows))
	for _, row := range existingRows {
		key := tokenKey{SessionID: row.SessionID, Day: row.Day, Model: row.Model, Type: row.Type}
		existing[key] = row.Tokens
	}
	for key, add := range deltas {
		total := existing[key] + add
		if err := tx.Exec(
			`INSERT INTO telemetry_daily_tokens (session_id, day, model, "type", tokens) VALUES (?, ?, ?, ?, ?)
			 ON CONFLICT (session_id, day, model, "type") DO UPDATE SET tokens = excluded.tokens`,
			int64(key.SessionID), key.Day, key.Model, key.Type, total,
		).Error; err != nil {
			return fmt.Errorf("telemetry: updating token summary: %w", err)
		}
	}
	return nil
}

func storeTools(tx *gorm.DB, deltas map[toolKey]*toolDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	seenSessions := make(map[session.SessionID]struct{})
	seenDays := make(map[string]struct{})
	rawIDs := make([]int64, 0)
	days := make([]string, 0)
	for key := range deltas {
		if _, ok := seenSessions[key.SessionID]; !ok {
			seenSessions[key.SessionID] = struct{}{}
			rawIDs = append(rawIDs, int64(key.SessionID))
		}
		if _, ok := seenDays[key.Day]; !ok {
			seenDays[key.Day] = struct{}{}
			days = append(days, key.Day)
		}
	}
	existingRows := make([]dailyToolRow, 0)
	if err := tx.Table("telemetry_daily_tools").Where("session_id IN ? AND day IN ?", rawIDs, days).Find(&existingRows).Error; err != nil {
		return fmt.Errorf("telemetry: loading tool summaries: %w", err)
	}
	existing := make(map[toolKey]dailyToolRow, len(existingRows))
	for _, row := range existingRows {
		key := toolKey{SessionID: row.SessionID, Day: row.Day, ToolName: row.ToolName}
		existing[key] = row
	}
	for key, delta := range deltas {
		row := existing[key]
		row.SessionID = key.SessionID
		row.Day = key.Day
		row.ToolName = key.ToolName
		row.Calls += delta.calls
		row.Failures += delta.failures
		row.DurationMS += delta.durationMS
		if err := tx.Exec(
			`INSERT INTO telemetry_daily_tools (session_id, day, tool_name, calls, failures, duration_ms)
			 VALUES (?, ?, ?, ?, ?, ?)
			 ON CONFLICT (session_id, day, tool_name) DO UPDATE SET
				calls = excluded.calls, failures = excluded.failures, duration_ms = excluded.duration_ms`,
			int64(row.SessionID), row.Day, row.ToolName, row.Calls, row.Failures, row.DurationMS,
		).Error; err != nil {
			return fmt.Errorf("telemetry: updating tool summary: %w", err)
		}
	}
	return nil
}

func storeDrops(tx *gorm.DB, deltas map[dropKey]int64) error {
	if len(deltas) == 0 {
		return nil
	}
	seenDays := make(map[string]struct{})
	days := make([]string, 0)
	for key := range deltas {
		if _, ok := seenDays[key.Day]; !ok {
			seenDays[key.Day] = struct{}{}
			days = append(days, key.Day)
		}
	}
	existingRows := make([]dropRow, 0)
	if err := tx.Table("telemetry_drops").Where("day IN ?", days).Find(&existingRows).Error; err != nil {
		return fmt.Errorf("telemetry: loading drop counts: %w", err)
	}
	existing := make(map[dropKey]int64, len(existingRows))
	for _, row := range existingRows {
		existing[dropKey{Day: row.Day, Reason: row.Reason}] = row.Records
	}
	for key, add := range deltas {
		total := existing[key] + add
		if err := tx.Exec(
			`INSERT INTO telemetry_drops (day, reason, records) VALUES (?, ?, ?)
			 ON CONFLICT (day, reason) DO UPDATE SET records = excluded.records`,
			key.Day, key.Reason, total,
		).Error; err != nil {
			return fmt.Errorf("telemetry: updating drop counts: %w", err)
		}
	}
	return nil
}

func dayLookupKeys(deltas map[dayKey]*dailyDelta) ([]int64, []string) {
	seenSessions := make(map[session.SessionID]struct{})
	seenDays := make(map[string]struct{})
	rawIDs := make([]int64, 0)
	days := make([]string, 0)
	for key := range deltas {
		if _, ok := seenSessions[key.SessionID]; !ok {
			seenSessions[key.SessionID] = struct{}{}
			rawIDs = append(rawIDs, int64(key.SessionID))
		}
		if _, ok := seenDays[key.Day]; !ok {
			seenDays[key.Day] = struct{}{}
			days = append(days, key.Day)
		}
	}
	return rawIDs, days
}

func localDay(at time.Time) string {
	return clock.Local(at).Format("2006-01-02")
}

func attrString(attrs map[string]any, name string) string {
	value, _ := attrs[name].(string)
	return value
}

func attrFloat(attrs map[string]any, name string) float64 {
	value, ok := attrFloatValue(attrs, name)
	if !ok {
		return 0
	}
	return value
}

func attrFloatValue(attrs map[string]any, name string) (float64, bool) {
	if text, ok := attrs[name].(string); ok {
		return parseDecimalNumberString(text)
	}
	return attrJSONFloatValue(attrs, name)
}

func attrInt(attrs map[string]any, name string) int64 {
	value, ok := attrFloatValue(attrs, name)
	if !ok {
		return 0
	}
	rounded, ok := roundInt64(value)
	if !ok {
		return 0
	}
	return rounded
}

func attrJSONInt(attrs map[string]any, name string) int64 {
	value, ok := attrJSONFloatValue(attrs, name)
	if !ok {
		return 0
	}
	rounded, ok := roundInt64(value)
	if !ok {
		return 0
	}
	return rounded
}

func attrJSONFloatValue(attrs map[string]any, name string) (float64, bool) {
	var value float64
	switch typed := attrs[name].(type) {
	case float64:
		value = typed
	case int64:
		value = float64(typed)
	case int:
		value = float64(typed)
	default:
		return 0, false
	}
	if !isFinite(value) {
		return 0, false
	}
	return value, true
}

// maxDecimalSignificantDigits bounds numeric strings to values where SQLite's
// text-to-REAL conversion matches strconv.ParseFloat.
const maxDecimalSignificantDigits = 19

func parseDecimalNumberString(text string) (float64, bool) {
	if text == "" {
		return 0, false
	}
	i := 0
	if text[i] == '+' || text[i] == '-' {
		i++
	}
	digits := 0
	significant := 0
	started := false
	consumeDigit := func() {
		if text[i] != '0' {
			started = true
		}
		if started {
			significant++
		}
		i++
		digits++
	}
	for i < len(text) && text[i] >= '0' && text[i] <= '9' {
		consumeDigit()
	}
	if i < len(text) && text[i] == '.' {
		i++
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			consumeDigit()
		}
	}
	if digits == 0 || significant > maxDecimalSignificantDigits {
		return 0, false
	}
	if i < len(text) && (text[i] == 'e' || text[i] == 'E') {
		i++
		if i < len(text) && (text[i] == '+' || text[i] == '-') {
			i++
		}
		exponentDigits := 0
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
			exponentDigits++
		}
		if exponentDigits == 0 {
			return 0, false
		}
	}
	if i != len(text) {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(text, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	if !isFinite(parsed) {
		return 0, false
	}
	return parsed, true
}

func roundInt64(value float64) (int64, bool) {
	rounded := math.Round(value)
	if !isFinite(rounded) || rounded < -9223372036854775808.0 || rounded >= 9223372036854775808.0 {
		return 0, false
	}
	return int64(rounded), true
}

func addInt64Saturating(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

func attrSuccess(attrs map[string]any, name string) (bool, bool) {
	switch value := attrs[name].(type) {
	case bool:
		return value, true
	case string:
		switch value {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

func metricCount(value float64) int64 {
	return int64(math.Round(value))
}
