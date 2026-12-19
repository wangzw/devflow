package telemetry

import (
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

var detailEventNames = []string{"api_request", "api_error", "tool_result"}

func (s service) rawSinceWithin(tx *gorm.DB) (time.Time, error) {
	base := s.now().Add(-s.retentionPeriod())
	watermark, found, err := loadCleanedUntil(tx)
	if err != nil {
		return time.Time{}, fmt.Errorf("telemetry: reading cleanup watermark: %w", err)
	}
	return effectiveRawSince(base, watermark, found), nil
}

func replayBucketIndex(at, from time.Time, width time.Duration) int64 {
	return int64(at.Sub(from) / width)
}

func (s service) Buckets(tx *gorm.DB, sessions []session.SessionID, from, to time.Time, width time.Duration) (map[session.SessionID][]Bucket, error) {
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
	rawSince, err := s.rawSinceWithin(tx)
	if err != nil {
		return nil, err
	}
	lower := from
	if rawSince.After(lower) {
		lower = rawSince
	}
	if !to.After(lower) {
		return result, nil
	}

	events := make([]eventRow, 0)
	if err := tx.Table("telemetry_events").
		Select("id, session_id, name, at, attrs").
		Where("session_id IN ? AND at >= ? AND at < ?", rawIDs, lower, to).
		Find(&events).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading replay events: %w", err)
	}
	points := make([]pointRow, 0)
	if err := tx.Table("telemetry_points").
		Select("id, session_id, metric, at, value, attrs").
		Where("session_id IN ? AND at >= ? AND at < ?", rawIDs, lower, to).
		Find(&points).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading replay points: %w", err)
	}

	buckets := make(map[session.SessionID]map[int64]*Bucket)
	getBucket := func(sid session.SessionID, at time.Time) *Bucket {
		index := replayBucketIndex(at, from, width)
		byIndex, ok := buckets[sid]
		if !ok {
			byIndex = make(map[int64]*Bucket)
			buckets[sid] = byIndex
		}
		bucket, ok := byIndex[index]
		if !ok {
			bucket = &Bucket{Start: from.Add(time.Duration(index) * width)}
			byIndex[index] = bucket
		}
		return bucket
	}

	for _, event := range events {
		attrs, decodeErr := decodeAttrs(event.Attrs)
		if decodeErr != nil {
			return nil, fmt.Errorf("telemetry: decoding replay event %d attrs: %w", event.ID, decodeErr)
		}
		bucket := getBucket(event.SessionID, normalizeTime(event.At))
		switch event.Name {
		case "api_request":
			bucket.Requests++
			tokens := requestTokens(attrs)
			bucket.Tokens.Input += tokens.Input
			bucket.Tokens.Output += tokens.Output
			bucket.Tokens.CacheRead += tokens.CacheRead
			bucket.Tokens.CacheCreation += tokens.CacheCreation
		case "api_error":
			bucket.Errors++
		case "tool_result":
			bucket.ToolCalls++
			if success, ok := attrBool(attrs, "success"); ok && !success {
				bucket.ToolFailures++
			}
		case "compaction":
			bucket.Compactions++
		case "subagent_completed":
			bucket.Subagents++
		}
	}
	for _, point := range points {
		if _, decodeErr := decodeAttrs(point.Attrs); decodeErr != nil {
			return nil, fmt.Errorf("telemetry: decoding replay point %d attrs: %w", point.ID, decodeErr)
		}
		bucket := getBucket(point.SessionID, normalizeTime(point.At))
		if point.Metric == "claude_code.active_time.total" {
			bucket.ActiveSeconds += point.Value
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
