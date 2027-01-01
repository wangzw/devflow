package telemetry

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/session"
)

const (
	rebuildReplayMinutesBegin = "-- rebuild-replay-minutes:begin"
	rebuildReplayMinutesEnd   = "-- rebuild-replay-minutes:end"

	// minuteUpsertRows keeps one upsert's 14 parameters per row below SQLite's
	// bound-variable limit.
	minuteUpsertRows = 500
)

var errRebuildNoTransaction = errors.New("telemetry: RebuildReplayMinutes requires a caller transaction")

type minuteKey struct {
	SessionID session.SessionID
	Minute    int64
}

type minuteDelta struct {
	records       int64
	requests      int64
	errors        int64
	toolCalls     int64
	toolFailures  int64
	compactions   int64
	subagents     int64
	tokens        Tokens
	activeSeconds float64
}

// unixMinute must divide like unixepoch(at) / 60 in the replay minutes
// migration, which truncates toward zero.
func unixMinute(at time.Time) int64 {
	return at.Unix() / 60
}

func minuteDeltaFor(m map[minuteKey]*minuteDelta, sid session.SessionID, at time.Time) *minuteDelta {
	key := minuteKey{SessionID: sid, Minute: unixMinute(at)}
	delta, ok := m[key]
	if !ok {
		delta = &minuteDelta{}
		m[key] = delta
	}
	return delta
}

func (d *minuteDelta) addEvent(name string, attrs map[string]any) {
	d.records++
	switch name {
	case "api_request":
		d.requests++
		tokens := requestTokens(attrs)
		d.tokens.Input = addInt64Saturating(d.tokens.Input, tokens.Input)
		d.tokens.Output = addInt64Saturating(d.tokens.Output, tokens.Output)
		d.tokens.CacheRead = addInt64Saturating(d.tokens.CacheRead, tokens.CacheRead)
		d.tokens.CacheCreation = addInt64Saturating(d.tokens.CacheCreation, tokens.CacheCreation)
	case "api_error":
		d.errors++
	case "tool_result":
		d.toolCalls++
		if success, ok := attrSuccess(attrs, "success"); ok && !success {
			d.toolFailures++
		}
	case "compaction":
		d.compactions++
	case "subagent_completed":
		d.subagents++
	}
}

func (d *minuteDelta) addPoint(metric string, value float64) {
	d.records++
	if metric == "claude_code.active_time.total" {
		d.activeSeconds += value
	}
}

func saturatingAddSQL(column string) string {
	return fmt.Sprintf(`%[1]s = CASE
			WHEN excluded.%[1]s > 0 AND %[1]s > 9223372036854775807 - excluded.%[1]s THEN 9223372036854775807
			WHEN excluded.%[1]s < 0 AND %[1]s < -9223372036854775807 - 1 - excluded.%[1]s THEN -9223372036854775807 - 1
			ELSE %[1]s + excluded.%[1]s
		END`, column)
}

var (
	minuteUpsertPrefix = `INSERT INTO telemetry_minutes (
		session_id, minute, records, requests, errors, tool_calls, tool_failures, compactions, subagents,
		input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, active_seconds
	) VALUES `
	minuteUpsertRow    = "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	minuteUpsertSuffix = ` ON CONFLICT (session_id, minute) DO UPDATE SET
		records = records + excluded.records,
		requests = requests + excluded.requests,
		errors = errors + excluded.errors,
		tool_calls = tool_calls + excluded.tool_calls,
		tool_failures = tool_failures + excluded.tool_failures,
		compactions = compactions + excluded.compactions,
		subagents = subagents + excluded.subagents,
		` + saturatingAddSQL("input_tokens") + `,
		` + saturatingAddSQL("output_tokens") + `,
		` + saturatingAddSQL("cache_read_tokens") + `,
		` + saturatingAddSQL("cache_creation_tokens") + `,
		active_seconds = active_seconds + excluded.active_seconds`
)

func storeMinutes(tx *gorm.DB, deltas map[minuteKey]*minuteDelta) error {
	keys := slices.SortedFunc(maps.Keys(deltas), func(a, b minuteKey) int {
		if c := cmp.Compare(a.SessionID, b.SessionID); c != 0 {
			return c
		}
		return cmp.Compare(a.Minute, b.Minute)
	})
	for chunk := range slices.Chunk(keys, minuteUpsertRows) {
		args := make([]any, 0, len(chunk)*14)
		for _, key := range chunk {
			d := deltas[key]
			args = append(args,
				int64(key.SessionID), key.Minute, d.records, d.requests, d.errors, d.toolCalls, d.toolFailures,
				d.compactions, d.subagents, d.tokens.Input, d.tokens.Output, d.tokens.CacheRead,
				d.tokens.CacheCreation, d.activeSeconds,
			)
		}
		query := minuteUpsertPrefix + strings.Repeat(minuteUpsertRow+", ", len(chunk)-1) + minuteUpsertRow + minuteUpsertSuffix
		if err := tx.Exec(query, args...).Error; err != nil {
			return fmt.Errorf("telemetry: updating replay minutes: %w", err)
		}
	}
	return nil
}

var replayMinutesRebuildSQL = sync.OnceValues(func() (string, error) {
	matches, err := fs.Glob(migrationFS(), "sqlite/*_replay_minutes.sql")
	if err != nil {
		return "", fmt.Errorf("telemetry: finding the replay minutes migration: %w", err)
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("telemetry: replay minutes migrations = %v, want exactly one", matches)
	}
	raw, err := fs.ReadFile(migrationFS(), matches[0])
	if err != nil {
		return "", fmt.Errorf("telemetry: reading %s: %w", matches[0], err)
	}
	_, rest, foundBegin := strings.Cut(string(raw), rebuildReplayMinutesBegin)
	body, _, foundEnd := strings.Cut(rest, rebuildReplayMinutesEnd)
	if !foundBegin || !foundEnd {
		return "", fmt.Errorf("telemetry: %s has no rebuild markers", matches[0])
	}
	return body, nil
})

// RebuildReplayMinutes rebuilds the minute summaries in telemetry_minutes from
// the raw events and points in tx, replacing every existing row, with the
// statements the replay minutes migration runs on upgrade. It runs inside the
// caller's write transaction and never begins or commits one. It returns an
// error when tx is not a transaction or a statement fails.
func RebuildReplayMinutes(tx *gorm.DB) error {
	if err := requireTransaction(tx); err != nil {
		return errRebuildNoTransaction
	}
	query, err := replayMinutesRebuildSQL()
	if err != nil {
		return err
	}
	if err := tx.Exec(query).Error; err != nil {
		return fmt.Errorf("telemetry: rebuilding replay minutes: %w", err)
	}
	return nil
}
