-- Recompute core numeric summary values from retained raw events without
-- changing the schema or raw event rows. Raw events are mapped to existing
-- telemetry_daily rows by the session and the row's [first_at, last_at]
-- interval, so historical day assignments stay independent of the current
-- local timezone. Sessions with overlapping or invalid daily intervals and
-- malformed raw event timestamps are skipped. Each summary column is updated
-- only when the mapped event count matches the stored count, and tool durations
-- require daily and per-tool call counts to match both ways; stored zero-call
-- tool rows are ignored by the stored-to-raw count check. Days whose raw events
-- are missing, partial or inconsistent keep their existing values.
--
-- Numeric parsing mirrors attrFloatValue and attrInt for finite decimal numeric
-- strings with at most 19 significant mantissa digits (from the first nonzero
-- digit through the end, excluding leading zeros, sign, decimal point and
-- exponent); invalid, boolean, empty, non-finite and longer strings contribute
-- zero, integer summaries reject values outside the int64 range and round half
-- away from zero before saturating integer sums at the int64 limits. JSON
-- numbers go through SQLite JSON extraction and REAL conversion: canonical JSON
-- numbers produced by Go encoding match Go parsing, but arbitrary JSON number
-- literals beyond double precision (for example a 20-significant-digit literal)
-- are parsed by SQLite and can differ from Go.
--
-- Integer sums accumulate in event_id order with int64 saturation. Go
-- accumulates and saturates each StoreBatch delta before adding it to the
-- stored row, and batch boundaries are not stored. A metric/day therefore
-- skips its update and keeps the existing value when event-order accumulation
-- saturates at any step, or when the day's positive values alone exceed
-- MaxInt64, or when its negative values alone fall below MinInt64. In those
-- cases some partition into StoreBatch deltas could saturate, so parity with
-- Go's per-batch accumulation cannot be guaranteed from raw events. When none
-- of the three bounds overflows, every batch partial sum stays within int64
-- and event-order accumulation matches Go. Non-target columns and token
-- tables stay unchanged. Floating duration sums can differ in the last bit
-- because SQLite SUM uses compensated summation instead of Go's per-batch
-- accumulation. Link and split token history is intentionally not rebuilt.

DROP TABLE IF EXISTS temp._telemetry_numeric_skipped_sessions;
DROP TABLE IF EXISTS temp._telemetry_numeric_mapped;
DROP TABLE IF EXISTS temp._telemetry_numeric_raw;
DROP TABLE IF EXISTS temp._telemetry_numeric_parsed;
DROP TABLE IF EXISTS temp._telemetry_numeric_int_ordered;
DROP TABLE IF EXISTS temp._telemetry_numeric_int_totals;
DROP TABLE IF EXISTS temp._telemetry_numeric_prompt_sums;
DROP TABLE IF EXISTS temp._telemetry_numeric_compaction_sums;
DROP TABLE IF EXISTS temp._telemetry_numeric_subagent_sums;
DROP TABLE IF EXISTS temp._telemetry_numeric_tool_sums;
DROP TABLE IF EXISTS temp._telemetry_numeric_tool_days;

CREATE TEMP TABLE _telemetry_numeric_skipped_sessions (
    session_id INTEGER NOT NULL PRIMARY KEY
);

INSERT OR IGNORE INTO temp._telemetry_numeric_skipped_sessions (session_id)
SELECT a.session_id
FROM telemetry_daily AS a
JOIN telemetry_daily AS b
  ON b.session_id = a.session_id
 AND b.day > a.day
WHERE julianday(a.first_at) <= julianday(b.last_at)
  AND julianday(b.first_at) <= julianday(a.last_at);

INSERT OR IGNORE INTO temp._telemetry_numeric_skipped_sessions (session_id)
SELECT session_id
FROM telemetry_daily
WHERE julianday(first_at) IS NULL
   OR julianday(last_at) IS NULL
   OR julianday(first_at) > julianday(last_at);

INSERT OR IGNORE INTO temp._telemetry_numeric_skipped_sessions (session_id)
SELECT DISTINCT session_id
FROM telemetry_events
WHERE name IN ('user_prompt', 'compaction', 'subagent_completed', 'tool_result')
  AND julianday(at) IS NULL;

CREATE TEMP TABLE _telemetry_numeric_mapped (
    event_id   INTEGER NOT NULL PRIMARY KEY,
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    name       TEXT NOT NULL,
    tool_name  TEXT NOT NULL
);

INSERT INTO temp._telemetry_numeric_mapped (event_id, session_id, day, name, tool_name)
SELECT
    e.id,
    e.session_id,
    d.day,
    e.name,
    CASE
        WHEN e.name = 'tool_result'
         AND json_valid(e.attrs)
         AND json_type(e.attrs) = 'object'
         AND json_type(e.attrs, '$.tool_name') = 'text'
        THEN json_extract(e.attrs, '$.tool_name')
        ELSE ''
    END
FROM telemetry_events AS e
JOIN telemetry_daily AS d
  ON d.session_id = e.session_id
 AND julianday(e.at) >= julianday(d.first_at)
 AND julianday(e.at) <= julianday(d.last_at)
WHERE e.name IN ('user_prompt', 'compaction', 'subagent_completed', 'tool_result')
  AND e.session_id NOT IN (
      SELECT session_id
      FROM temp._telemetry_numeric_skipped_sessions
  );

CREATE TEMP TABLE _telemetry_numeric_raw (
    event_id   INTEGER NOT NULL,
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    name       TEXT NOT NULL,
    tool_name  TEXT NOT NULL,
    attr       TEXT NOT NULL,
    raw_type   TEXT,
    raw_value
);

INSERT INTO temp._telemetry_numeric_raw
SELECT
    m.event_id,
    m.session_id,
    m.day,
    m.name,
    m.tool_name,
    'prompt_length',
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_type(e.attrs, '$.prompt_length')
    END,
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_extract(e.attrs, '$.prompt_length')
    END
FROM temp._telemetry_numeric_mapped AS m
JOIN telemetry_events AS e ON e.id = m.event_id
WHERE m.name = 'user_prompt'

UNION ALL

SELECT
    m.event_id,
    m.session_id,
    m.day,
    m.name,
    m.tool_name,
    'pre_tokens',
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_type(e.attrs, '$.pre_tokens')
    END,
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_extract(e.attrs, '$.pre_tokens')
    END
FROM temp._telemetry_numeric_mapped AS m
JOIN telemetry_events AS e ON e.id = m.event_id
WHERE m.name = 'compaction'

UNION ALL

SELECT
    m.event_id,
    m.session_id,
    m.day,
    m.name,
    m.tool_name,
    'post_tokens',
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_type(e.attrs, '$.post_tokens')
    END,
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_extract(e.attrs, '$.post_tokens')
    END
FROM temp._telemetry_numeric_mapped AS m
JOIN telemetry_events AS e ON e.id = m.event_id
WHERE m.name = 'compaction'

UNION ALL

SELECT
    m.event_id,
    m.session_id,
    m.day,
    m.name,
    m.tool_name,
    'duration_ms',
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_type(e.attrs, '$.duration_ms')
    END,
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_extract(e.attrs, '$.duration_ms')
    END
FROM temp._telemetry_numeric_mapped AS m
JOIN telemetry_events AS e ON e.id = m.event_id
WHERE m.name = 'subagent_completed'

UNION ALL

SELECT
    m.event_id,
    m.session_id,
    m.day,
    m.name,
    m.tool_name,
    'duration_ms',
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_type(e.attrs, '$.duration_ms')
    END,
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs) = 'object'
        THEN json_extract(e.attrs, '$.duration_ms')
    END
FROM temp._telemetry_numeric_mapped AS m
JOIN telemetry_events AS e ON e.id = m.event_id
WHERE m.name = 'tool_result';

CREATE TEMP TABLE _telemetry_numeric_parsed AS
WITH raw AS (
    SELECT
        event_id,
        session_id,
        day,
        name,
        tool_name,
        attr,
        raw_type,
        CASE
            WHEN raw_type = 'text' THEN CAST(raw_value AS TEXT)
            ELSE ''
        END AS text_value,
        CASE
            WHEN raw_type IN ('integer', 'real') THEN CAST(raw_value AS REAL)
        END AS number_value
    FROM temp._telemetry_numeric_raw
),
normalized AS (
    SELECT
        *,
        CASE
            WHEN substr(text_value, 1, 1) IN ('+', '-') THEN substr(text_value, 2)
            ELSE text_value
        END AS unsigned
    FROM raw
),
parts AS (
    SELECT
        *,
        instr(upper(unsigned), 'E') AS exponent_pos
    FROM normalized
),
split AS (
    SELECT
        *,
        CASE
            WHEN exponent_pos > 0 THEN substr(unsigned, 1, exponent_pos - 1)
            ELSE unsigned
        END AS mantissa,
        CASE
            WHEN exponent_pos > 0 THEN substr(unsigned, exponent_pos + 1)
            ELSE ''
        END AS exponent
    FROM parts
),
validated AS (
    SELECT
        *,
        CASE
            WHEN raw_type = 'text'
             AND text_value <> ''
             AND text_value NOT GLOB '*[^0-9+.eE-]*'
             AND replace(mantissa, '.', '') <> ''
             AND replace(mantissa, '.', '') NOT GLOB '*[^0-9]*'
             AND length(mantissa) - length(replace(mantissa, '.', '')) <= 1
             AND length(ltrim(replace(mantissa, '.', ''), '0')) <= 19
             AND (
                exponent_pos = 0
                OR (
                    (
                        CASE
                            WHEN substr(exponent, 1, 1) IN ('+', '-') THEN substr(exponent, 2)
                            ELSE exponent
                        END
                    ) <> ''
                    AND (
                        CASE
                            WHEN substr(exponent, 1, 1) IN ('+', '-') THEN substr(exponent, 2)
                            ELSE exponent
                        END
                    ) NOT GLOB '*[^0-9]*'
                )
             )
            THEN CAST(text_value AS REAL)
        END AS text_number
    FROM split
),
bounded AS (
    SELECT
        event_id,
        session_id,
        day,
        name,
        tool_name,
        attr,
        CASE
            WHEN number_value BETWEEN -1.7976931348623157e308 AND 1.7976931348623157e308
            THEN number_value
            WHEN text_number BETWEEN -1.7976931348623157e308 AND 1.7976931348623157e308
            THEN text_number
            ELSE NULL
        END AS value
    FROM validated
),
truncated AS (
    SELECT
        *,
        CASE
            WHEN value >= -9223372036854775808.0 AND value < 9223372036854775808.0
            THEN CAST(value AS INTEGER)
        END AS whole
    FROM bounded
)
SELECT
    event_id,
    session_id,
    day,
    name,
    tool_name,
    attr,
    value,
    CASE
        WHEN whole IS NULL THEN NULL
        WHEN value >= 0 THEN
            whole + CASE WHEN value - whole >= 0.5 THEN 1 ELSE 0 END
        ELSE
            whole - CASE WHEN value - whole <= -0.5 THEN 1 ELSE 0 END
    END AS int_value
FROM truncated;

CREATE TEMP TABLE _telemetry_numeric_int_ordered AS
SELECT
    session_id,
    day,
    attr,
    event_id,
    COALESCE(int_value, 0) AS value,
    ROW_NUMBER() OVER (
        PARTITION BY session_id, day, attr
        ORDER BY event_id
    ) AS rn,
    COUNT(*) OVER (PARTITION BY session_id, day, attr) AS total
FROM temp._telemetry_numeric_parsed
WHERE (name = 'user_prompt' AND attr = 'prompt_length')
   OR (name = 'compaction' AND attr IN ('pre_tokens', 'post_tokens'));

CREATE INDEX _telemetry_numeric_int_ordered_key
    ON _telemetry_numeric_int_ordered (session_id, day, attr, rn);

CREATE TEMP TABLE _telemetry_numeric_int_totals AS
WITH RECURSIVE accumulated (
    session_id,
    day,
    attr,
    event_id,
    rn,
    total,
    total_value,
    saturated,
    positive_total,
    positive_overflow,
    negative_total,
    negative_overflow
) AS (
    SELECT
        session_id,
        day,
        attr,
        event_id,
        rn,
        total,
        value,
        0,
        CASE WHEN value > 0 THEN value ELSE 0 END,
        0,
        CASE WHEN value < 0 THEN value ELSE 0 END,
        0
    FROM temp._telemetry_numeric_int_ordered
    WHERE rn = 1
    UNION ALL
    SELECT
        o.session_id,
        o.day,
        o.attr,
        o.event_id,
        o.rn,
        o.total,
        CASE
            WHEN o.value > 0 THEN
                CASE
                    WHEN a.total_value > 9223372036854775807 - o.value
                    THEN 9223372036854775807
                    ELSE a.total_value + o.value
                END
            WHEN o.value < 0 THEN
                CASE
                    WHEN a.total_value < (-9223372036854775807 - 1) - o.value
                    THEN -9223372036854775807 - 1
                    ELSE a.total_value + o.value
                END
            ELSE a.total_value
        END,
        CASE
            WHEN (o.value > 0 AND a.total_value > 9223372036854775807 - o.value)
              OR (o.value < 0 AND a.total_value < (-9223372036854775807 - 1) - o.value)
            THEN 1
            ELSE a.saturated
        END,
        CASE
            WHEN o.value > 0 THEN
                CASE
                    WHEN a.positive_total > 9223372036854775807 - o.value
                    THEN 9223372036854775807
                    ELSE a.positive_total + o.value
                END
            ELSE a.positive_total
        END,
        CASE
            WHEN o.value > 0 AND a.positive_total > 9223372036854775807 - o.value
            THEN 1
            ELSE a.positive_overflow
        END,
        CASE
            WHEN o.value < 0 THEN
                CASE
                    WHEN a.negative_total < (-9223372036854775807 - 1) - o.value
                    THEN -9223372036854775807 - 1
                    ELSE a.negative_total + o.value
                END
            ELSE a.negative_total
        END,
        CASE
            WHEN o.value < 0 AND a.negative_total < (-9223372036854775807 - 1) - o.value
            THEN 1
            ELSE a.negative_overflow
        END
    FROM accumulated AS a
    JOIN temp._telemetry_numeric_int_ordered AS o
      ON o.session_id = a.session_id
     AND o.day = a.day
     AND o.attr = a.attr
     AND o.rn = a.rn + 1
)
SELECT
    session_id,
    day,
    attr,
    total AS events,
    total_value AS sum_value,
    CASE
        WHEN saturated = 1 OR positive_overflow = 1 OR negative_overflow = 1 THEN 1
        ELSE 0
    END AS saturated
FROM accumulated
WHERE rn = total;

CREATE TEMP TABLE _telemetry_numeric_prompt_sums AS
SELECT
    session_id,
    day,
    events,
    sum_value AS prompt_length
FROM temp._telemetry_numeric_int_totals
WHERE attr = 'prompt_length'
  AND saturated = 0;

CREATE TEMP TABLE _telemetry_numeric_compaction_sums AS
SELECT
    session_id,
    day,
    SUM(CASE WHEN attr = 'pre_tokens' THEN events ELSE 0 END) AS events,
    COALESCE(MAX(CASE WHEN attr = 'pre_tokens' THEN sum_value END), 0) AS pre_tokens,
    MAX(CASE WHEN attr = 'pre_tokens' AND saturated = 0 THEN 1 ELSE 0 END) AS pre_valid,
    COALESCE(MAX(CASE WHEN attr = 'post_tokens' THEN sum_value END), 0) AS post_tokens,
    MAX(CASE WHEN attr = 'post_tokens' AND saturated = 0 THEN 1 ELSE 0 END) AS post_valid
FROM temp._telemetry_numeric_int_totals
WHERE attr IN ('pre_tokens', 'post_tokens')
GROUP BY session_id, day;

CREATE TEMP TABLE _telemetry_numeric_subagent_sums AS
SELECT
    session_id,
    day,
    COUNT(*) AS events,
    SUM(COALESCE(value, 0)) AS duration_ms
FROM temp._telemetry_numeric_parsed
WHERE name = 'subagent_completed' AND attr = 'duration_ms'
GROUP BY session_id, day;

CREATE TEMP TABLE _telemetry_numeric_tool_sums AS
SELECT
    session_id,
    day,
    tool_name,
    COUNT(*) AS calls,
    SUM(COALESCE(value, 0)) AS duration_ms
FROM temp._telemetry_numeric_parsed
WHERE name = 'tool_result' AND attr = 'duration_ms'
GROUP BY session_id, day, tool_name;

UPDATE telemetry_daily
SET prompt_length = (
    SELECT s.prompt_length
    FROM temp._telemetry_numeric_prompt_sums AS s
    WHERE s.session_id = telemetry_daily.session_id
      AND s.day = telemetry_daily.day
      AND s.events = telemetry_daily.prompts
)
WHERE EXISTS (
    SELECT 1
    FROM temp._telemetry_numeric_prompt_sums AS s
    WHERE s.session_id = telemetry_daily.session_id
      AND s.day = telemetry_daily.day
      AND s.events = telemetry_daily.prompts
);

UPDATE telemetry_daily
SET compaction_pre_tokens = (
    SELECT s.pre_tokens
    FROM temp._telemetry_numeric_compaction_sums AS s
    WHERE s.session_id = telemetry_daily.session_id
      AND s.day = telemetry_daily.day
      AND s.events = telemetry_daily.compactions
      AND s.pre_valid = 1
)
WHERE EXISTS (
    SELECT 1
    FROM temp._telemetry_numeric_compaction_sums AS s
    WHERE s.session_id = telemetry_daily.session_id
      AND s.day = telemetry_daily.day
      AND s.events = telemetry_daily.compactions
      AND s.pre_valid = 1
);

UPDATE telemetry_daily
SET compaction_post_tokens = (
    SELECT s.post_tokens
    FROM temp._telemetry_numeric_compaction_sums AS s
    WHERE s.session_id = telemetry_daily.session_id
      AND s.day = telemetry_daily.day
      AND s.events = telemetry_daily.compactions
      AND s.post_valid = 1
)
WHERE EXISTS (
    SELECT 1
    FROM temp._telemetry_numeric_compaction_sums AS s
    WHERE s.session_id = telemetry_daily.session_id
      AND s.day = telemetry_daily.day
      AND s.events = telemetry_daily.compactions
      AND s.post_valid = 1
);

UPDATE telemetry_daily
SET subagent_duration_ms = (
    SELECT s.duration_ms
    FROM temp._telemetry_numeric_subagent_sums AS s
    WHERE s.session_id = telemetry_daily.session_id
      AND s.day = telemetry_daily.day
      AND s.events = telemetry_daily.subagents
)
WHERE EXISTS (
    SELECT 1
    FROM temp._telemetry_numeric_subagent_sums AS s
    WHERE s.session_id = telemetry_daily.session_id
      AND s.day = telemetry_daily.day
      AND s.events = telemetry_daily.subagents
);

CREATE TEMP TABLE _telemetry_numeric_tool_days (
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    PRIMARY KEY (session_id, day)
);

INSERT OR IGNORE INTO temp._telemetry_numeric_tool_days (session_id, day)
SELECT d.session_id, d.day
FROM telemetry_daily AS d
WHERE EXISTS (
        SELECT 1
        FROM temp._telemetry_numeric_tool_sums AS b
        WHERE b.session_id = d.session_id
          AND b.day = d.day
    )
  AND d.tool_calls = (
        SELECT SUM(x.calls)
        FROM temp._telemetry_numeric_tool_sums AS x
        WHERE x.session_id = d.session_id
          AND x.day = d.day
    )
  AND NOT EXISTS (
        SELECT 1
        FROM temp._telemetry_numeric_tool_sums AS b2
        LEFT JOIN telemetry_daily_tools AS t
          ON t.session_id = b2.session_id
         AND t.day = b2.day
         AND t.tool_name = b2.tool_name
        WHERE b2.session_id = d.session_id
          AND b2.day = d.day
          AND (t.calls IS NULL OR t.calls != b2.calls)
    )
  AND NOT EXISTS (
        -- Stored zero-call rows are ignored in the reverse check and keep
        -- their duration because the update requires a matching raw group.
        SELECT 1
        FROM telemetry_daily_tools AS t
        WHERE t.session_id = d.session_id
          AND t.day = d.day
          AND t.calls != 0
          AND NOT EXISTS (
              SELECT 1
              FROM temp._telemetry_numeric_tool_sums AS b3
              WHERE b3.session_id = t.session_id
                AND b3.day = t.day
                AND b3.tool_name = t.tool_name
                AND b3.calls = t.calls
          )
    );

UPDATE telemetry_daily_tools
SET duration_ms = (
    SELECT b.duration_ms
    FROM temp._telemetry_numeric_tool_sums AS b
    WHERE b.session_id = telemetry_daily_tools.session_id
      AND b.day = telemetry_daily_tools.day
      AND b.tool_name = telemetry_daily_tools.tool_name
      AND b.calls = telemetry_daily_tools.calls
)
WHERE EXISTS (
    SELECT 1
    FROM temp._telemetry_numeric_tool_days AS f
    WHERE f.session_id = telemetry_daily_tools.session_id
      AND f.day = telemetry_daily_tools.day
)
  AND EXISTS (
    SELECT 1
    FROM temp._telemetry_numeric_tool_sums AS b
    WHERE b.session_id = telemetry_daily_tools.session_id
      AND b.day = telemetry_daily_tools.day
      AND b.tool_name = telemetry_daily_tools.tool_name
      AND b.calls = telemetry_daily_tools.calls
);

DROP TABLE IF EXISTS temp._telemetry_numeric_skipped_sessions;
DROP TABLE IF EXISTS temp._telemetry_numeric_mapped;
DROP TABLE IF EXISTS temp._telemetry_numeric_raw;
DROP TABLE IF EXISTS temp._telemetry_numeric_parsed;
DROP TABLE IF EXISTS temp._telemetry_numeric_int_ordered;
DROP TABLE IF EXISTS temp._telemetry_numeric_int_totals;
DROP TABLE IF EXISTS temp._telemetry_numeric_prompt_sums;
DROP TABLE IF EXISTS temp._telemetry_numeric_compaction_sums;
DROP TABLE IF EXISTS temp._telemetry_numeric_subagent_sums;
DROP TABLE IF EXISTS temp._telemetry_numeric_tool_sums;
DROP TABLE IF EXISTS temp._telemetry_numeric_tool_days;
