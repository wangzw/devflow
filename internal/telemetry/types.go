package telemetry

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

// Service is the telemetry module's interface to other modules.
type Service interface {
	// LastReceived returns each session's most recent received time for stored
	// telemetry, read from telemetry_sessions. Sessions without telemetry are
	// absent from the result.
	LastReceived(tx *gorm.DB, sessions []session.SessionID) (map[session.SessionID]time.Time, error)
	// RawSince returns the later of now minus retention and the stored cleanup
	// watermark, reading the watermark in its own read-only transaction.
	RawSince() time.Time
	// RawSinceTx returns the later of now minus retention and the stored cleanup
	// watermark, reading the watermark in tx. A read failure returns an error.
	RawSinceTx(tx *gorm.DB) (time.Time, error)
	// Buckets returns each session's aligned activity segments counting the
	// records in [lower, to), where lower is the later of from and RawSince, and
	// omits segments without records. A whole-minute width places segments from
	// the whole minute holding lower, so the first may start before lower, and
	// reads whole minutes from the minute summaries and the partial minutes at
	// both ends from raw rows; other widths place segments from from and read
	// only raw rows. Undecodable attributes of a raw row read return an error.
	Buckets(tx *gorm.DB, sessions []session.SessionID, from, to time.Time, width time.Duration) (map[session.SessionID][]Bucket, error)
	// BucketsWithRawSince returns each session's aligned activity segments like
	// Buckets, using rawSince instead of recomputing RawSince both as the
	// cutoff and, for whole-minute widths, to place the segments.
	BucketsWithRawSince(tx *gorm.DB, sessions []session.SessionID, from, to time.Time, width time.Duration, rawSince time.Time) (map[session.SessionID][]Bucket, error)
	// Daily returns each session's daily summaries from telemetry_daily and
	// telemetry_daily_tokens over the inclusive day range from through to.
	Daily(tx *gorm.DB, sessions []session.SessionID, from, to Day) (map[session.SessionID][]DaySummary, error)
	// Details returns at most limit api_request, api_error and tool_result
	// records for one session in [from, to), ordered by at and event ID and
	// continuing strictly after after. It truncates rows before RawSince and
	// returns a next cursor only when more records remain.
	Details(tx *gorm.DB, s session.SessionID, from, to time.Time, after *Cursor, limit int) ([]Record, *Cursor, error)
	// Drops returns drop counts by day and reason over the inclusive day range
	// from through to, sorted by day and reason.
	Drops(tx *gorm.DB, from, to Day) ([]DayDrops, error)
	// LinkTokens returns the total tokens attributed to each link ID across all
	// sessions and days, read from telemetry_link_tokens. Links without requests
	// have the zero value, and empty input returns an empty map.
	LinkTokens(tx *gorm.DB, links []ledger.LinkID) (map[ledger.LinkID]Tokens, error)
	// LinkTokensByDay returns the token totals per local day for the given links
	// in the inclusive range from through to. An empty bound is unbounded, an
	// inverted range or empty input returns an empty map, and days without
	// request rows are absent.
	LinkTokensByDay(tx *gorm.DB, links []ledger.LinkID, from, to Day) (map[Day]Tokens, error)
	// SessionUsage returns token attribution, request count and tool uses for
	// each session over the inclusive day range from through to. Empty bounds
	// are unbounded, an inverted range or empty input returns an empty map, and
	// sessions without data have the zero value and a non-nil empty Tools slice.
	SessionUsage(tx *gorm.DB, sessions []session.SessionID, from, to Day) (map[session.SessionID]Usage, error)
	// SessionTokensByDay returns the token totals per local day and attribution
	// class for the given sessions combined, over the inclusive day range from
	// through to. Empty bounds are unbounded, an inverted range or empty input
	// returns an empty map, and days without split rows are absent.
	SessionTokensByDay(tx *gorm.DB, sessions []session.SessionID, from, to Day) (map[Day]AttributionTokens, error)
}

// Tokens holds token counts for the four token classes.
type Tokens struct {
	Input         int64
	Output        int64
	CacheRead     int64
	CacheCreation int64
}

// Day is a calendar date in the local time zone formatted as YYYY-MM-DD.
type Day string

// ToolUse counts calls and failures of one tool.
type ToolUse struct {
	Name     string
	Calls    int
	Failures int
}

// Usage holds one session's token attribution, request count and tool uses.
type Usage struct {
	Overhead     Tokens
	Attributed   Tokens
	Unattributed Tokens
	Requests     int
	Tools        []ToolUse
}

// AttributionTokens holds token totals for the overhead, attributed and
// unattributed attribution classes.
type AttributionTokens struct {
	Overhead     Tokens
	Attributed   Tokens
	Unattributed Tokens
}

// DaySummary is one session's daily summary for replay.
type DaySummary struct {
	Day                                       Day
	ActiveSeconds                             float64
	Requests, Errors, ToolCalls, ToolFailures int
	Compactions, Subagents                    int
	Tokens                                    Tokens
}

// DayDrops is the number of records dropped for one reason on one day.
type DayDrops struct {
	Day    Day
	Reason string
	Count  int
}

// Record is one replay detail event with its saved attributes.
type Record struct {
	ID    int64
	Name  string
	At    time.Time
	Attrs map[string]any
}

// Cursor identifies the last detail record returned on a page.
type Cursor struct {
	At time.Time
	ID int64
}

// Bucket is one aligned activity segment for a session.
type Bucket struct {
	Start                                     time.Time
	ActiveSeconds                             float64
	Requests, Errors, ToolCalls, ToolFailures int
	Compactions, Subagents                    int
	Tokens                                    Tokens
}

// RunID identifies a telemetry_runs row. Zero means none.
type RunID int64

// ValueKind is the scalar type of an OTLP attribute value.
type ValueKind uint8

const (
	// ValueString is a string attribute value.
	ValueString ValueKind = iota
	// ValueBool is a boolean attribute value.
	ValueBool
	// ValueInt is a signed integer attribute value.
	ValueInt
	// ValueDouble is a floating-point attribute value.
	ValueDouble
)

// AttributeValue is one scalar OTLP attribute value.
type AttributeValue struct {
	Kind   ValueKind
	Str    string
	Bool   bool
	Int    int64
	Double float64
}

// StringValue returns a string attribute value.
func StringValue(v string) AttributeValue {
	return AttributeValue{Kind: ValueString, Str: v}
}

// BoolValue returns a boolean attribute value.
func BoolValue(v bool) AttributeValue {
	return AttributeValue{Kind: ValueBool, Bool: v}
}

// IntValue returns an integer attribute value.
func IntValue(v int64) AttributeValue {
	return AttributeValue{Kind: ValueInt, Int: v}
}

// DoubleValue returns a floating-point attribute value.
func DoubleValue(v float64) AttributeValue {
	return AttributeValue{Kind: ValueDouble, Double: v}
}

// LogRecord is one parsed OTLP log record passed to the whitelist.
type LogRecord struct {
	Name     string
	Sequence int64
	At       time.Time
	Attrs    map[string]AttributeValue
}

// MetricPoint is one parsed OTLP metric data point passed to the whitelist.
type MetricPoint struct {
	Name    string
	StartAt time.Time
	At      time.Time
	Value   float64
	Attrs   map[string]AttributeValue
}

// Event is the whitelisted part of one telemetry event. Attrs is a canonical
// JSON object containing only the attributes kept for the event.
type Event struct {
	Name     string
	Sequence int64
	At       time.Time
	Attrs    string
}

// Point is the whitelisted part of one metric data point. Attrs is a canonical
// JSON object and AttrsHash is the SHA-256 hex digest of Attrs.
type Point struct {
	Metric    string
	StartAt   time.Time
	At        time.Time
	Value     float64
	Attrs     string
	AttrsHash string
}

// BatchEvent is one whitelisted event waiting to be stored. Key is only used
// in memory to choose the run and is never written to the database.
type BatchEvent struct {
	Key        string
	SessionID  session.SessionID
	ReceivedAt time.Time
	Event
}

// BatchPoint is one whitelisted metric point waiting to be stored. Key is only
// used in memory to choose the run and is never written to the database.
type BatchPoint struct {
	Key        string
	SessionID  session.SessionID
	ReceivedAt time.Time
	Point
}

// DropCount is the number of records dropped for one reason at one time.
type DropCount struct {
	At      time.Time
	Reason  string
	Records int
}

// Batch is one write round passed to StoreBatch.
type Batch struct {
	Events []BatchEvent
	Points []BatchPoint
	Drops  []DropCount
	// Links maps active agent-link keys to link IDs for request attribution.
	Links linkTable
}

// WriteResult reports what StoreBatch changed. NewRuns maps session keys to
// runs created in the transaction; the caller adds them to its cache only
// after the transaction commits.
type WriteResult struct {
	NewRuns        map[string]RunID
	InsertedEvents int
	InsertedPoints int
}
