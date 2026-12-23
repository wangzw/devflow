-- Recompute tool_result failure counts from retained raw events without changing
-- the schema. Raw tool_result rows are mapped to existing telemetry_daily rows by
-- the session and the row's [first_at, last_at] interval, so historical day
-- assignments stay independent of the current local timezone. Sessions with
-- overlapping daily intervals are skipped. A day is updated only when its mapped
-- calls match both telemetry_daily.tool_calls and every telemetry_daily_tools row,
-- so days with cleaned, missing or inconsistent data keep their existing values.

DROP TABLE IF EXISTS temp._telemetry_tool_result_backfill;
DROP TABLE IF EXISTS temp._telemetry_tool_result_backfill_days;

CREATE TEMP TABLE _telemetry_tool_result_backfill (
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    tool_name  TEXT NOT NULL,
    calls      INTEGER NOT NULL,
    failures   INTEGER NOT NULL
);

INSERT INTO temp._telemetry_tool_result_backfill (session_id, day, tool_name, calls, failures)
SELECT
    e.session_id,
    d.day,
    CASE
        WHEN json_valid(e.attrs) AND json_type(e.attrs, '$.tool_name') = 'text'
        THEN json_extract(e.attrs, '$.tool_name')
        ELSE ''
    END AS tool_name,
    COUNT(*) AS calls,
    SUM(
        CASE
            WHEN json_valid(e.attrs)
             AND (
                json_type(e.attrs, '$.success') = 'false'
                OR (
                    json_type(e.attrs, '$.success') = 'text'
                    AND json_extract(e.attrs, '$.success') = 'false'
                )
             )
            THEN 1
            ELSE 0
        END
    ) AS failures
FROM telemetry_events AS e
JOIN telemetry_daily AS d
  ON d.session_id = e.session_id
 AND julianday(e.at) >= julianday(d.first_at)
 AND julianday(e.at) <= julianday(d.last_at)
WHERE e.name = 'tool_result'
  AND e.session_id NOT IN (
      SELECT a.session_id
      FROM telemetry_daily AS a
      JOIN telemetry_daily AS b
        ON b.session_id = a.session_id
       AND b.day > a.day
      WHERE julianday(a.first_at) <= julianday(b.last_at)
        AND julianday(b.first_at) <= julianday(a.last_at)
  )
GROUP BY e.session_id, d.day, tool_name;

CREATE TEMP TABLE _telemetry_tool_result_backfill_days (
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    failures   INTEGER NOT NULL
);

INSERT INTO temp._telemetry_tool_result_backfill_days (session_id, day, failures)
SELECT
    d.session_id,
    d.day,
    SUM(b.failures) AS failures
FROM telemetry_daily AS d
JOIN temp._telemetry_tool_result_backfill AS b
  ON b.session_id = d.session_id
 AND b.day = d.day
WHERE d.tool_calls = (
        SELECT SUM(x.calls)
        FROM temp._telemetry_tool_result_backfill AS x
        WHERE x.session_id = d.session_id AND x.day = d.day
    )
  AND NOT EXISTS (
        SELECT 1
        FROM temp._telemetry_tool_result_backfill AS b2
        LEFT JOIN telemetry_daily_tools AS t
          ON t.session_id = b2.session_id
         AND t.day = b2.day
         AND t.tool_name = b2.tool_name
        WHERE b2.session_id = d.session_id
          AND b2.day = d.day
          AND (t.calls IS NULL OR t.calls != b2.calls)
    )
  AND NOT EXISTS (
        SELECT 1
        FROM telemetry_daily_tools AS t
        WHERE t.session_id = d.session_id
          AND t.day = d.day
          AND t.calls != 0
          AND NOT EXISTS (
              SELECT 1
              FROM temp._telemetry_tool_result_backfill AS b3
              WHERE b3.session_id = t.session_id
                AND b3.day = t.day
                AND b3.tool_name = t.tool_name
                AND b3.calls = t.calls
          )
    )
GROUP BY d.session_id, d.day;

UPDATE telemetry_daily
SET tool_failures = (
    SELECT f.failures
    FROM temp._telemetry_tool_result_backfill_days AS f
    WHERE f.session_id = telemetry_daily.session_id
      AND f.day = telemetry_daily.day
)
WHERE EXISTS (
    SELECT 1
    FROM temp._telemetry_tool_result_backfill_days AS f
    WHERE f.session_id = telemetry_daily.session_id
      AND f.day = telemetry_daily.day
);

UPDATE telemetry_daily_tools
SET failures = (
    SELECT b.failures
    FROM temp._telemetry_tool_result_backfill AS b
    JOIN temp._telemetry_tool_result_backfill_days AS f
      ON f.session_id = b.session_id
     AND f.day = b.day
    WHERE b.session_id = telemetry_daily_tools.session_id
      AND b.day = telemetry_daily_tools.day
      AND b.tool_name = telemetry_daily_tools.tool_name
      AND b.calls = telemetry_daily_tools.calls
)
WHERE EXISTS (
    SELECT 1
    FROM temp._telemetry_tool_result_backfill AS b
    JOIN temp._telemetry_tool_result_backfill_days AS f
      ON f.session_id = b.session_id
     AND f.day = b.day
    WHERE b.session_id = telemetry_daily_tools.session_id
      AND b.day = telemetry_daily_tools.day
      AND b.tool_name = telemetry_daily_tools.tool_name
      AND b.calls = telemetry_daily_tools.calls
);

DROP TABLE IF EXISTS temp._telemetry_tool_result_backfill;
DROP TABLE IF EXISTS temp._telemetry_tool_result_backfill_days;
