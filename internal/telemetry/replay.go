package telemetry

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

var detailEventNames = []string{"api_request", "api_error", "tool_result"}

func replayBucketIndex(at, from time.Time, width time.Duration) int64 {
	return int64(at.Sub(from) / width)
}

const replayEventAttrCacheLimit = 4096

type replayEventAttrs struct {
	tokens       Tokens
	toolFailures int
}

// replayBucketSQLExpr returns the SQL expression and arguments computing the
// bucket index of the UTC stored timestamp column at, matching
// replayBucketIndex for a positive whole-second width.
func replayBucketSQLExpr(from time.Time, width time.Duration) (string, []any) {
	from = normalizeTime(from)
	seconds := int64(width / time.Second)
	if from.Nanosecond() == 0 {
		return "((unixepoch(at) - ?) / ?)", []any{from.Unix(), seconds}
	}
	const fracExpr = `CASE WHEN substr(at,20,1)='.' THEN substr(substr(substr(at,21),1,` +
		`CASE WHEN instr(substr(at,21),'Z')>0 THEN instr(substr(at,21),'Z')-1 ` +
		`WHEN instr(substr(at,21),'+')>0 THEN instr(substr(at,21),'+')-1 ` +
		`WHEN instr(substr(at,21),'-')>0 THEN instr(substr(at,21),'-')-1 ELSE 9 END)` +
		`||'000000000',1,9) ELSE '000000000' END`
	expr := `((unixepoch(at) - ?) / ?) - CASE WHEN ((unixepoch(at) - ?) % ?) = 0 AND (` + fracExpr + `) < ? THEN 1 ELSE 0 END`
	return expr, []any{
		from.Unix(), seconds,
		from.Unix(), seconds,
		fmt.Sprintf("%09d", from.Nanosecond()),
	}
}

func replayEventPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func replayDecodeEventAttrs(raw string) (replayEventAttrs, error) {
	attrs, err := decodeAttrs(raw)
	if err != nil {
		return replayEventAttrs{}, err
	}
	var out replayEventAttrs
	out.tokens = requestTokens(attrs)
	if success, ok := attrSuccess(attrs, "success"); ok && !success {
		out.toolFailures = 1
	}
	return out, nil
}

// loadReplayEventBuckets accumulates raw events for rawIDs in [lower, to) into
// buckets selected by getBucket, indexing each event relative to origin and
// width, and returns an error if reading or decoding fails.
func loadReplayEventBuckets(
	tx *gorm.DB,
	rawIDs []int64,
	origin, lower, to time.Time,
	width time.Duration,
	getBucket func(session.SessionID, int64) *Bucket,
) error {
	bucketExpr, bucketArgs := replayBucketSQLExpr(origin, width)
	args := make([]any, 0, len(bucketArgs)+len(rawIDs)+2)
	args = append(args, bucketArgs...)
	for _, id := range rawIDs {
		args = append(args, id)
	}
	args = append(args, lower.UTC(), to.UTC())
	query := "SELECT id, session_id, name, " + bucketExpr + " AS bucket, attrs FROM telemetry_events " +
		"WHERE session_id IN (" + replayEventPlaceholders(len(rawIDs)) + ") AND at >= ? AND at < ?"
	rows, err := tx.Raw(query, args...).Rows()
	if err != nil {
		return fmt.Errorf("telemetry: loading replay events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	cache := make(map[string]replayEventAttrs)
	for rows.Next() {
		var (
			id      int64
			sid     int64
			name    string
			bucket  int64
			rawAttr string
		)
		if err := rows.Scan(&id, &sid, &name, &bucket, &rawAttr); err != nil {
			return fmt.Errorf("telemetry: loading replay events: %w", err)
		}
		parsed, ok := cache[rawAttr]
		if !ok {
			var decodeErr error
			parsed, decodeErr = replayDecodeEventAttrs(rawAttr)
			if decodeErr != nil {
				return fmt.Errorf("telemetry: decoding replay event %d attrs: %w", id, decodeErr)
			}
			if len(cache) < replayEventAttrCacheLimit {
				cache[rawAttr] = parsed
			}
		}
		b := getBucket(session.SessionID(sid), bucket)
		switch name {
		case "api_request":
			b.Requests++
			b.Tokens.Input += parsed.tokens.Input
			b.Tokens.Output += parsed.tokens.Output
			b.Tokens.CacheRead += parsed.tokens.CacheRead
			b.Tokens.CacheCreation += parsed.tokens.CacheCreation
		case "api_error":
			b.Errors++
		case "tool_result":
			b.ToolCalls++
			b.ToolFailures += parsed.toolFailures
		case "compaction":
			b.Compactions++
		case "subagent_completed":
			b.Subagents++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("telemetry: loading replay events: %w", err)
	}
	return nil
}

// loadReplayRawBuckets accumulates the raw events and points of rawIDs in
// [lower, to) into buckets selected by getBucket, indexing each record
// relative to origin and width, and returns an error if reading or decoding
// fails.
func loadReplayRawBuckets(
	tx *gorm.DB,
	rawIDs []int64,
	origin, lower, to time.Time,
	width time.Duration,
	getBucket func(session.SessionID, int64) *Bucket,
) error {
	if !to.After(lower) {
		return nil
	}
	getBucketAt := func(sid session.SessionID, at time.Time) *Bucket {
		return getBucket(sid, replayBucketIndex(at, origin, width))
	}
	if width%time.Second == 0 {
		if err := loadReplayEventBuckets(tx, rawIDs, origin, lower, to, width, getBucket); err != nil {
			return err
		}
	} else {
		events := make([]eventRow, 0)
		if err := tx.Table("telemetry_events").
			Select("id, session_id, name, at, attrs").
			Where("session_id IN ? AND at >= ? AND at < ?", rawIDs, lower, to).
			Find(&events).Error; err != nil {
			return fmt.Errorf("telemetry: loading replay events: %w", err)
		}
		for _, event := range events {
			parsed, decodeErr := replayDecodeEventAttrs(event.Attrs)
			if decodeErr != nil {
				return fmt.Errorf("telemetry: decoding replay event %d attrs: %w", event.ID, decodeErr)
			}
			bucket := getBucketAt(event.SessionID, normalizeTime(event.At))
			switch event.Name {
			case "api_request":
				bucket.Requests++
				bucket.Tokens.Input += parsed.tokens.Input
				bucket.Tokens.Output += parsed.tokens.Output
				bucket.Tokens.CacheRead += parsed.tokens.CacheRead
				bucket.Tokens.CacheCreation += parsed.tokens.CacheCreation
			case "api_error":
				bucket.Errors++
			case "tool_result":
				bucket.ToolCalls++
				bucket.ToolFailures += parsed.toolFailures
			case "compaction":
				bucket.Compactions++
			case "subagent_completed":
				bucket.Subagents++
			}
		}
	}
	points := make([]pointRow, 0)
	if err := tx.Table("telemetry_points").
		Select("id, session_id, metric, at, value, attrs").
		Where("session_id IN ? AND at >= ? AND at < ?", rawIDs, lower, to).
		Find(&points).Error; err != nil {
		return fmt.Errorf("telemetry: loading replay points: %w", err)
	}
	for _, point := range points {
		if _, decodeErr := decodeAttrs(point.Attrs); decodeErr != nil {
			return fmt.Errorf("telemetry: decoding replay point %d attrs: %w", point.ID, decodeErr)
		}
		bucket := getBucketAt(point.SessionID, normalizeTime(point.At))
		if point.Metric == "claude_code.active_time.total" {
			bucket.ActiveSeconds += point.Value
		}
	}
	return nil
}

// loadReplayMinuteBuckets adds the telemetry_minutes rows of rawIDs for the
// whole minutes in [first, end) to buckets selected by getBucket, and returns
// an error if reading fails. origin, first and end must be whole minutes and
// width a positive whole number of minutes.
func loadReplayMinuteBuckets(
	tx *gorm.DB,
	rawIDs []int64,
	origin, first, end time.Time,
	width time.Duration,
	getBucket func(session.SessionID, int64) *Bucket,
) error {
	args := make([]any, 0, len(rawIDs)+2)
	for _, id := range rawIDs {
		args = append(args, id)
	}
	args = append(args, unixMinute(first), unixMinute(end))
	rows, err := tx.Raw(
		"SELECT session_id, minute, requests, errors, tool_calls, tool_failures, compactions, subagents, "+
			"input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, active_seconds "+
			"FROM telemetry_minutes WHERE session_id IN ("+replayEventPlaceholders(len(rawIDs))+") AND minute >= ? AND minute < ?",
		args...,
	).Rows()
	if err != nil {
		return fmt.Errorf("telemetry: loading replay minutes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	originSeconds := origin.Unix()
	widthSeconds := int64(width / time.Second)
	var (
		bucket    *Bucket
		bucketSID int64
		bucketIdx int64
	)
	for rows.Next() {
		var (
			sid, minute                                                          int64
			requests, apiErrors, toolCalls, toolFailures, compactions, subagents int64
			tokens                                                               Tokens
			activeSeconds                                                        float64
		)
		if err := rows.Scan(
			&sid, &minute, &requests, &apiErrors, &toolCalls, &toolFailures, &compactions, &subagents,
			&tokens.Input, &tokens.Output, &tokens.CacheRead, &tokens.CacheCreation, &activeSeconds,
		); err != nil {
			return fmt.Errorf("telemetry: loading replay minutes: %w", err)
		}
		index := (minute*60 - originSeconds) / widthSeconds
		if bucket == nil || sid != bucketSID || index != bucketIdx {
			bucket = getBucket(session.SessionID(sid), index)
			bucketSID, bucketIdx = sid, index
		}
		bucket.ActiveSeconds += activeSeconds
		bucket.Requests += int(requests)
		bucket.Errors += int(apiErrors)
		bucket.ToolCalls += int(toolCalls)
		bucket.ToolFailures += int(toolFailures)
		bucket.Compactions += int(compactions)
		bucket.Subagents += int(subagents)
		bucket.Tokens.Input += tokens.Input
		bucket.Tokens.Output += tokens.Output
		bucket.Tokens.CacheRead += tokens.CacheRead
		bucket.Tokens.CacheCreation += tokens.CacheCreation
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("telemetry: loading replay minutes: %w", err)
	}
	return nil
}

func (s service) Buckets(tx *gorm.DB, sessions []session.SessionID, from, to time.Time, width time.Duration) (map[session.SessionID][]Bucket, error) {
	return s.buckets(tx, sessions, from, to, width, func() (time.Time, error) {
		return s.rawSinceWithin(tx)
	})
}

func (s service) BucketsWithRawSince(tx *gorm.DB, sessions []session.SessionID, from, to time.Time, width time.Duration, rawSince time.Time) (map[session.SessionID][]Bucket, error) {
	return s.buckets(tx, sessions, from, to, width, func() (time.Time, error) {
		return rawSince, nil
	})
}

func (s service) buckets(tx *gorm.DB, sessions []session.SessionID, from, to time.Time, width time.Duration, rawSinceAt func() (time.Time, error)) (map[session.SessionID][]Bucket, error) {
	result := make(map[session.SessionID][]Bucket)
	if width <= 0 {
		return nil, apperr.New(apperr.InvalidArgument, "telemetry buckets: width must be positive")
	}
	rawIDs := uniqueSessionIDs(sessions)
	if len(rawIDs) == 0 {
		return result, nil
	}
	from = normalizeTime(from)
	to = normalizeTime(to)
	if !to.After(from) {
		return result, nil
	}
	rawSince, err := rawSinceAt()
	if err != nil {
		return nil, err
	}
	lower := from
	if rawSince.After(lower) {
		lower = normalizeTime(rawSince)
	}
	if !to.After(lower) {
		return result, nil
	}
	origin := from
	if width%time.Minute == 0 {
		origin = lower.Truncate(time.Minute)
	}

	buckets := make(map[session.SessionID]map[int64]*Bucket)
	getBucket := func(sid session.SessionID, index int64) *Bucket {
		byIndex, ok := buckets[sid]
		if !ok {
			byIndex = make(map[int64]*Bucket)
			buckets[sid] = byIndex
		}
		bucket, ok := byIndex[index]
		if !ok {
			bucket = &Bucket{Start: origin.Add(time.Duration(index) * width)}
			byIndex[index] = bucket
		}
		return bucket
	}

	firstMinute := origin
	if firstMinute.Before(lower) {
		firstMinute = firstMinute.Add(time.Minute)
	}
	endMinute := to.Truncate(time.Minute)
	if width%time.Minute != 0 || !firstMinute.Before(endMinute) {
		if err := loadReplayRawBuckets(tx, rawIDs, origin, lower, to, width, getBucket); err != nil {
			return nil, err
		}
	} else {
		if err := loadReplayRawBuckets(tx, rawIDs, origin, lower, firstMinute, width, getBucket); err != nil {
			return nil, err
		}
		if err := loadReplayMinuteBuckets(tx, rawIDs, origin, firstMinute, endMinute, width, getBucket); err != nil {
			return nil, err
		}
		if err := loadReplayRawBuckets(tx, rawIDs, origin, endMinute, to, width, getBucket); err != nil {
			return nil, err
		}
	}

	for sid, byIndex := range buckets {
		indexes := make([]int64, 0, len(byIndex))
		for index := range byIndex {
			indexes = append(indexes, index)
		}
		sort.Slice(indexes, func(i, j int) bool { return indexes[i] < indexes[j] })
		list := make([]Bucket, 0, len(indexes))
		for _, index := range indexes {
			list = append(list, *byIndex[index])
		}
		result[sid] = list
	}
	return result, nil
}

func addDailyToken(tokens *Tokens, tokenType string, value int64) {
	switch tokenType {
	case tokenTypeInput:
		tokens.Input += value
	case tokenTypeOutput:
		tokens.Output += value
	case tokenTypeCacheRead, "cacheRead":
		tokens.CacheRead += value
	case tokenTypeCacheCreation, "cacheCreation":
		tokens.CacheCreation += value
	}
}

func (s service) Daily(tx *gorm.DB, sessions []session.SessionID, from, to Day) (map[session.SessionID][]DaySummary, error) {
	result := make(map[session.SessionID][]DaySummary)
	if len(sessions) == 0 || invertedDayRange(from, to) {
		return result, nil
	}
	rawIDs := uniqueSessionIDs(sessions)

	query := tx.Table("telemetry_daily").Where("session_id IN ?", rawIDs)
	query = applyDayRange(query, from, to)
	rows := make([]dailyRow, 0)
	if err := query.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading replay daily summaries: %w", err)
	}
	tokenQuery := tx.Table("telemetry_daily_tokens").Where("session_id IN ?", rawIDs)
	tokenQuery = applyDayRange(tokenQuery, from, to)
	tokenRows := make([]dailyTokenRow, 0)
	if err := tokenQuery.Find(&tokenRows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading replay daily tokens: %w", err)
	}

	bySession := make(map[session.SessionID]map[Day]*DaySummary)
	getSummary := func(sid session.SessionID, day Day) *DaySummary {
		byDay, ok := bySession[sid]
		if !ok {
			byDay = make(map[Day]*DaySummary)
			bySession[sid] = byDay
		}
		summary, ok := byDay[day]
		if !ok {
			summary = &DaySummary{Day: day}
			byDay[day] = summary
		}
		return summary
	}
	for _, row := range rows {
		summary := getSummary(row.SessionID, Day(row.Day))
		summary.ActiveSeconds = row.ActiveUserSeconds + row.ActiveCLISeconds
		summary.Requests = int(row.APIRequests)
		summary.Errors = int(row.APIErrors)
		summary.ToolCalls = int(row.ToolCalls)
		summary.ToolFailures = int(row.ToolFailures)
		summary.Compactions = int(row.Compactions)
		summary.Subagents = int(row.Subagents)
	}
	for _, row := range tokenRows {
		summary := getSummary(row.SessionID, Day(row.Day))
		addDailyToken(&summary.Tokens, row.Type, row.Tokens)
	}

	for sid, byDay := range bySession {
		days := make([]Day, 0, len(byDay))
		for day := range byDay {
			days = append(days, day)
		}
		sort.Slice(days, func(i, j int) bool { return days[i] < days[j] })
		list := make([]DaySummary, 0, len(days))
		for _, day := range days {
			list = append(list, *byDay[day])
		}
		result[sid] = list
	}
	return result, nil
}

func (s service) Details(tx *gorm.DB, sid session.SessionID, from, to time.Time, after *Cursor, limit int) ([]Record, *Cursor, error) {
	if limit <= 0 {
		return nil, nil, apperr.New(apperr.InvalidArgument, "telemetry details: limit must be positive")
	}
	records := make([]Record, 0)
	from = normalizeTime(from)
	to = normalizeTime(to)
	if !to.After(from) {
		return records, nil, nil
	}
	rawSince, err := s.rawSinceWithin(tx)
	if err != nil {
		return nil, nil, err
	}
	lower := from
	if rawSince.After(lower) {
		lower = rawSince
	}
	if !to.After(lower) {
		return records, nil, nil
	}

	query := tx.Table("telemetry_events").
		Select("id, name, at, attrs").
		Where("session_id = ? AND name IN ? AND at >= ? AND at < ?", int64(sid), detailEventNames, lower, to)
	if after != nil {
		at := normalizeTime(after.At)
		query = query.Where("(at > ? OR (at = ? AND id > ?))", at, at, after.ID)
	}
	fetchLimit := limit + 1
	if fetchLimit <= 0 {
		fetchLimit = limit
	}
	rows := make([]eventRow, 0)
	if err := query.Order("at, id").Limit(fetchLimit).Find(&rows).Error; err != nil {
		return nil, nil, fmt.Errorf("telemetry: loading replay details: %w", err)
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	for _, row := range rows {
		attrs, decodeErr := decodeAttrs(row.Attrs)
		if decodeErr != nil {
			return nil, nil, fmt.Errorf("telemetry: decoding replay detail %d attrs: %w", row.ID, decodeErr)
		}
		records = append(records, Record{
			ID:    row.ID,
			Name:  row.Name,
			At:    normalizeTime(row.At),
			Attrs: attrs,
		})
	}
	if !hasMore || len(records) == 0 {
		return records, nil, nil
	}
	last := records[len(records)-1]
	return records, &Cursor{At: last.At, ID: last.ID}, nil
}

func (s service) Drops(tx *gorm.DB, from, to Day) ([]DayDrops, error) {
	drops := make([]DayDrops, 0)
	if invertedDayRange(from, to) {
		return drops, nil
	}
	query := tx.Table("telemetry_drops").Select("day, reason, records")
	query = applyDayRange(query, from, to)
	rows := make([]dropRow, 0)
	if err := query.Order("day, reason").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading replay drops: %w", err)
	}
	for _, row := range rows {
		drops = append(drops, DayDrops{Day: Day(row.Day), Reason: row.Reason, Count: int(row.Records)})
	}
	return drops, nil
}
