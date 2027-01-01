-- Create telemetry_minutes, the per-session totals of raw telemetry for each
-- UTC minute (Unix seconds divided by 60), and fill it from the retained raw
-- events and points with the writer's accounting. Rows whose at SQLite cannot
-- parse are skipped.
--
-- Values come from the top-level keys of attrs through json_each, so a row whose
-- attrs are not valid JSON or not an object counts only in records and by
-- name. Tokens accept JSON numbers only, converted to REAL as Go decodes them,
-- and are rounded half away from zero by truncation because SQLite round()
-- rounds 0.49999999999999994 up. Values outside int64 count as zero. StoreBatch
-- builds attrs with json.Marshal of a map, so the attrs it stores never repeat
-- a key; attrs that do, or that hold numbers Go cannot decode, can count
-- differently from Go.
--
-- Token sums saturate at the int64 limits instead of failing: each value is
-- split into its quotient and remainder by 2^32, both sum without overflow, and
-- the exact total is clamped. The writer saturates in arrival order, so both
-- agree whenever a minute's values of one token type share a sign.
-- active_seconds uses compensated summation and can differ from the writer in
-- the last bits.
--
-- JSON is parsed once per row through json_each: JSON functions inside the
-- inlined CTEs would run again for every reference to their result. The
-- counting scans read the tables NOT INDEXED because an index scan looks up
-- every row again.
-- RebuildReplayMinutes runs the statements between the rebuild markers, so
-- they must stay rerunnable.

CREATE TABLE telemetry_minutes (
    session_id            INTEGER NOT NULL,
    minute                INTEGER NOT NULL,
    records               INTEGER NOT NULL DEFAULT 0,
    requests              INTEGER NOT NULL DEFAULT 0,
    errors                INTEGER NOT NULL DEFAULT 0,
    tool_calls            INTEGER NOT NULL DEFAULT 0,
    tool_failures         INTEGER NOT NULL DEFAULT 0,
    compactions           INTEGER NOT NULL DEFAULT 0,
    subagents             INTEGER NOT NULL DEFAULT 0,
    input_tokens          INTEGER NOT NULL DEFAULT 0,
    output_tokens         INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
    active_seconds        REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (session_id, minute)
) WITHOUT ROWID;

CREATE INDEX idx_telemetry_minutes_minute ON telemetry_minutes (minute);

-- rebuild-replay-minutes:begin
DELETE FROM telemetry_minutes;

WITH
event_totals AS (
    SELECT
        session_id,
        unixepoch(at) / 60 AS minute,
        COUNT(*) AS records,
        SUM(name = 'api_request') AS requests,
        SUM(name = 'api_error') AS errors,
        SUM(name = 'tool_result') AS tool_calls,
        SUM(name = 'compaction') AS compactions,
        SUM(name = 'subagent_completed') AS subagents
    FROM telemetry_events NOT INDEXED
    WHERE unixepoch(at) IS NOT NULL
    GROUP BY session_id, minute
),
failure_totals AS (
    SELECT
        e.session_id,
        unixepoch(e.at) / 60 AS minute,
        COUNT(*) AS tool_failures
    FROM telemetry_events AS e
    WHERE e.name = 'tool_result'
      AND unixepoch(e.at) IS NOT NULL
      AND EXISTS (
          SELECT 1
          FROM json_each(CASE WHEN json_valid(e.attrs) THEN e.attrs END) AS j
          WHERE j.key = 'success'
            AND (j.type = 'false' OR (j.type = 'text' AND j.value = 'false'))
      )
    GROUP BY e.session_id, minute
),
point_totals AS (
    SELECT
        session_id,
        unixepoch(at) / 60 AS minute,
        COUNT(*) AS records,
        TOTAL(CASE WHEN metric = 'claude_code.active_time.total' THEN value END) AS active_seconds
    FROM telemetry_points NOT INDEXED
    WHERE unixepoch(at) IS NOT NULL
    GROUP BY session_id, minute
),
token_values AS (
    SELECT
        e.session_id,
        unixepoch(e.at) / 60 AS minute,
        CASE j.key
            WHEN 'input_tokens' THEN 0
            WHEN 'output_tokens' THEN 1
            WHEN 'cache_read_tokens' THEN 2
            ELSE 3
        END AS kind,
        CAST(j.value AS REAL) AS value
    FROM telemetry_events AS e
    JOIN json_each(CASE WHEN json_valid(e.attrs) THEN e.attrs END) AS j
    WHERE e.name = 'api_request'
      AND unixepoch(e.at) IS NOT NULL
      AND j.key IN ('input_tokens', 'output_tokens', 'cache_read_tokens', 'cache_creation_tokens')
      AND j.type IN ('integer', 'real')
),
token_truncated AS (
    SELECT
        session_id,
        minute,
        kind,
        value,
        CASE
            WHEN value >= -9223372036854775808.0 AND value < 9223372036854775808.0
            THEN CAST(value AS INTEGER)
        END AS whole
    FROM token_values
),
token_rounded AS (
    SELECT
        session_id,
        minute,
        kind,
        CASE
            WHEN whole IS NULL THEN 0
            WHEN value - whole >= 0.5 THEN whole + 1
            WHEN value - whole <= -0.5 THEN whole - 1
            ELSE whole
        END AS tokens
    FROM token_truncated
),
token_parts AS (
    SELECT
        session_id,
        minute,
        kind,
        SUM(tokens / 4294967296) AS high,
        SUM(tokens % 4294967296) AS low
    FROM token_rounded
    GROUP BY session_id, minute, kind
),
token_carried AS (
    SELECT
        session_id,
        minute,
        kind,
        high + low / 4294967296 - (low % 4294967296 < 0) AS high,
        low % 4294967296 + (low % 4294967296 < 0) * 4294967296 AS low
    FROM token_parts
),
token_totals AS (
    SELECT
        session_id,
        minute,
        kind,
        CASE
            WHEN high > 2147483647 THEN 9223372036854775807
            WHEN high < -2147483648 THEN -9223372036854775807 - 1
            ELSE high * 4294967296 + low
        END AS tokens
    FROM token_carried
),
minute_parts AS (
    SELECT
        session_id, minute, records, requests, errors, tool_calls, 0 AS tool_failures,
        compactions, subagents, 0 AS input_tokens, 0 AS output_tokens,
        0 AS cache_read_tokens, 0 AS cache_creation_tokens, 0.0 AS active_seconds
    FROM event_totals
    UNION ALL
    SELECT
        session_id, minute, 0, 0, 0, 0, tool_failures,
        0, 0, 0, 0,
        0, 0, 0.0
    FROM failure_totals
    UNION ALL
    SELECT
        session_id, minute, records, 0, 0, 0, 0,
        0, 0, 0, 0,
        0, 0, active_seconds
    FROM point_totals
    UNION ALL
    SELECT
        session_id, minute, 0, 0, 0, 0, 0,
        0, 0, CASE WHEN kind = 0 THEN tokens ELSE 0 END, CASE WHEN kind = 1 THEN tokens ELSE 0 END,
        CASE WHEN kind = 2 THEN tokens ELSE 0 END, CASE WHEN kind = 3 THEN tokens ELSE 0 END, 0.0
    FROM token_totals
)
INSERT INTO telemetry_minutes (
    session_id, minute, records, requests, errors, tool_calls, tool_failures,
    compactions, subagents, input_tokens, output_tokens, cache_read_tokens,
    cache_creation_tokens, active_seconds
)
SELECT
    session_id,
    minute,
    SUM(records),
    SUM(requests),
    SUM(errors),
    SUM(tool_calls),
    SUM(tool_failures),
    SUM(compactions),
    SUM(subagents),
    SUM(input_tokens),
    SUM(output_tokens),
    SUM(cache_read_tokens),
    SUM(cache_creation_tokens),
    TOTAL(active_seconds)
FROM minute_parts
GROUP BY session_id, minute;
-- rebuild-replay-minutes:end
