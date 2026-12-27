package telemetry

import (
	"fmt"
	"sort"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

type linkTokenSumRow struct {
	LinkID ledger.LinkID `gorm:"column:link_id"`
	Type   string        `gorm:"column:type"`
	Tokens int64         `gorm:"column:tokens"`
}

type linkDaySumRow struct {
	Day    string `gorm:"column:day"`
	Type   string `gorm:"column:type"`
	Tokens int64  `gorm:"column:tokens"`
}

type splitSumRow struct {
	SessionID  session.SessionID `gorm:"column:session_id"`
	Attributed string            `gorm:"column:attributed"`
	Type       string            `gorm:"column:type"`
	Tokens     int64             `gorm:"column:tokens"`
}

type splitDaySumRow struct {
	Day        string `gorm:"column:day"`
	Attributed string `gorm:"column:attributed"`
	Type       string `gorm:"column:type"`
	Tokens     int64  `gorm:"column:tokens"`
}

type sessionRequestSumRow struct {
	SessionID session.SessionID `gorm:"column:session_id"`
	Requests  int64             `gorm:"column:requests"`
}

type sessionToolSumRow struct {
	SessionID session.SessionID `gorm:"column:session_id"`
	ToolName  string            `gorm:"column:tool_name"`
	Calls     int64             `gorm:"column:calls"`
	Failures  int64             `gorm:"column:failures"`
}

// LinkTokens returns the total tokens attributed to each link ID across all
// sessions and days, read from telemetry_link_tokens. Links without requests
// have the zero value, and empty input returns an empty map.
func (service) LinkTokens(tx *gorm.DB, links []ledger.LinkID) (map[ledger.LinkID]Tokens, error) {
	result := make(map[ledger.LinkID]Tokens)
	if len(links) == 0 {
		return result, nil
	}
	rawIDs := make([]int64, 0, len(links))
	seen := make(map[ledger.LinkID]struct{}, len(links))
	for _, id := range links {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		rawIDs = append(rawIDs, int64(id))
		result[id] = Tokens{}
	}
	rows := make([]linkTokenSumRow, 0)
	if err := tx.Table("telemetry_link_tokens").
		Select(`link_id, "type", SUM(tokens) AS tokens`).
		Where("link_id IN ?", rawIDs).
		Group(`link_id, "type"`).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading link tokens: %w", err)
	}
	for _, row := range rows {
		tokens, ok := result[row.LinkID]
		if !ok {
			continue
		}
		addToken(&tokens, row.Type, row.Tokens)
		result[row.LinkID] = tokens
	}
	return result, nil
}

// LinkTokensByDay returns the token totals per local day for the given links
// in the inclusive range from through to. An empty bound is unbounded, an
// inverted range or empty input returns an empty map, and days without request
// rows are absent.
func (service) LinkTokensByDay(tx *gorm.DB, links []ledger.LinkID, from, to Day) (map[Day]Tokens, error) {
	result := make(map[Day]Tokens)
	if len(links) == 0 || invertedDayRange(from, to) {
		return result, nil
	}
	rawIDs := make([]int64, 0, len(links))
	seen := make(map[ledger.LinkID]struct{}, len(links))
	for _, id := range links {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		rawIDs = append(rawIDs, int64(id))
	}
	query := tx.Table("telemetry_link_tokens").
		Select(`day, "type", SUM(tokens) AS tokens`).
		Where("link_id IN ?", rawIDs)
	query = applyDayRange(query, from, to)
	rows := make([]linkDaySumRow, 0)
	if err := query.Group(`day, "type"`).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading link tokens by day: %w", err)
	}
	for _, row := range rows {
		day := Day(row.Day)
		tokens := result[day]
		addToken(&tokens, row.Type, row.Tokens)
		result[day] = tokens
	}
	return result, nil
}

// SessionUsage returns token attribution, request count and tool uses for each
// session over the inclusive day range from through to. Empty bounds are
// unbounded, an inverted range or empty input returns an empty map, and
// sessions without data have the zero value and a non-nil empty Tools slice.
func (service) SessionUsage(tx *gorm.DB, sessions []session.SessionID, from, to Day) (map[session.SessionID]Usage, error) {
	result := make(map[session.SessionID]Usage)
	if len(sessions) == 0 || invertedDayRange(from, to) {
		return result, nil
	}
	rawIDs := make([]int64, 0, len(sessions))
	seen := make(map[session.SessionID]struct{}, len(sessions))
	for _, id := range sessions {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		rawIDs = append(rawIDs, int64(id))
		result[id] = Usage{Tools: make([]ToolUse, 0)}
	}

	splitQuery := tx.Table("telemetry_daily_split").
		Select(`session_id, attributed, "type", SUM(tokens) AS tokens`).
		Where("session_id IN ?", rawIDs)
	splitQuery = applyDayRange(splitQuery, from, to)
	splitRows := make([]splitSumRow, 0)
	if err := splitQuery.Group(`session_id, attributed, "type"`).Find(&splitRows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading session token splits: %w", err)
	}
	for _, row := range splitRows {
		usage, ok := result[row.SessionID]
		if !ok {
			continue
		}
		switch row.Attributed {
		case overhead:
			addToken(&usage.Overhead, row.Type, row.Tokens)
		case link:
			addToken(&usage.Attributed, row.Type, row.Tokens)
		case unattributed:
			addToken(&usage.Unattributed, row.Type, row.Tokens)
		default:
			continue
		}
		result[row.SessionID] = usage
	}

	requestQuery := tx.Table("telemetry_daily").
		Select("session_id, SUM(api_requests) AS requests").
		Where("session_id IN ?", rawIDs)
	requestQuery = applyDayRange(requestQuery, from, to)
	requestRows := make([]sessionRequestSumRow, 0)
	if err := requestQuery.Group("session_id").Find(&requestRows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading session request counts: %w", err)
	}
	for _, row := range requestRows {
		usage, ok := result[row.SessionID]
		if !ok {
			continue
		}
		usage.Requests = int(row.Requests)
		result[row.SessionID] = usage
	}

	toolQuery := tx.Table("telemetry_daily_tools").
		Select("session_id, tool_name, SUM(calls) AS calls, SUM(failures) AS failures").
		Where("session_id IN ?", rawIDs)
	toolQuery = applyDayRange(toolQuery, from, to)
	toolRows := make([]sessionToolSumRow, 0)
	if err := toolQuery.Group("session_id, tool_name").Find(&toolRows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading session tool uses: %w", err)
	}
	for _, row := range toolRows {
		usage, ok := result[row.SessionID]
		if !ok {
			continue
		}
		usage.Tools = append(usage.Tools, ToolUse{
			Name:     row.ToolName,
			Calls:    int(row.Calls),
			Failures: int(row.Failures),
		})
		result[row.SessionID] = usage
	}
	for id, usage := range result {
		sort.Slice(usage.Tools, func(i, j int) bool {
			return usage.Tools[i].Name < usage.Tools[j].Name
		})
		result[id] = usage
	}
	return result, nil
}

// SessionTokensByDay returns the token totals per local day and attribution
// class for the given sessions combined, over the inclusive day range from
// through to. Empty bounds are unbounded, an inverted range or empty input
// returns an empty map, and days without split rows are absent.
func (service) SessionTokensByDay(tx *gorm.DB, sessions []session.SessionID, from, to Day) (map[Day]AttributionTokens, error) {
	result := make(map[Day]AttributionTokens)
	if len(sessions) == 0 || invertedDayRange(from, to) {
		return result, nil
	}
	rawIDs := make([]int64, 0, len(sessions))
	seen := make(map[session.SessionID]struct{}, len(sessions))
	for _, id := range sessions {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		rawIDs = append(rawIDs, int64(id))
	}
	query := tx.Table("telemetry_daily_split").
		Select(`day, attributed, "type", SUM(tokens) AS tokens`).
		Where("session_id IN ?", rawIDs)
	query = applyDayRange(query, from, to)
	rows := make([]splitDaySumRow, 0)
	if err := query.Group(`day, attributed, "type"`).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("telemetry: loading session tokens by day: %w", err)
	}
	for _, row := range rows {
		day := Day(row.Day)
		tokens := result[day]
		switch row.Attributed {
		case overhead:
			addToken(&tokens.Overhead, row.Type, row.Tokens)
		case link:
			addToken(&tokens.Attributed, row.Type, row.Tokens)
		case unattributed:
			addToken(&tokens.Unattributed, row.Type, row.Tokens)
		default:
			continue
		}
		result[day] = tokens
	}
	return result, nil
}

func invertedDayRange(from, to Day) bool {
	return from != "" && to != "" && string(from) > string(to)
}

func applyDayRange(query *gorm.DB, from, to Day) *gorm.DB {
	if from != "" {
		query = query.Where("day >= ?", string(from))
	}
	if to != "" {
		query = query.Where("day <= ?", string(to))
	}
	return query
}

func addToken(tokens *Tokens, tokenType string, value int64) {
	switch tokenType {
	case tokenTypeInput:
		tokens.Input += value
	case tokenTypeOutput:
		tokens.Output += value
	case tokenTypeCacheRead:
		tokens.CacheRead += value
	case tokenTypeCacheCreation:
		tokens.CacheCreation += value
	}
}
