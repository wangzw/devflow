-- Normalize request counts in the token history tables without changing the
-- schema or raw events. Older writers added one request to every token type
-- row in a group, while the current convention stores each group's request
-- count only in the "input" row and leaves the other types at zero. Each group
-- stores the full request count R in every row of the group, so MAX(requests)
-- recovers R even when only some token types exist; SUM(requests) / 4 would
-- truncate partial groups. The group maximum is moved to the input row, other
-- types are zeroed, groups with a positive maximum but no input row get a
-- zero-token input row, and rows with zero tokens and zero requests are
-- deleted. Both temporary tables are dropped at the start and end so the
-- migration can be rerun.

DROP TABLE IF EXISTS temp._telemetry_link_request_totals;
DROP TABLE IF EXISTS temp._telemetry_split_request_totals;

CREATE TEMP TABLE _telemetry_link_request_totals (
    link_id    INTEGER NOT NULL,
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    requests   INTEGER NOT NULL,
    PRIMARY KEY (link_id, session_id, day)
);

INSERT INTO temp._telemetry_link_request_totals (link_id, session_id, day, requests)
SELECT link_id, session_id, day, MAX(requests)
FROM telemetry_link_tokens
GROUP BY link_id, session_id, day
HAVING MAX(requests) > 0;

CREATE TEMP TABLE _telemetry_split_request_totals (
    session_id INTEGER NOT NULL,
    day        TEXT NOT NULL,
    attributed TEXT NOT NULL,
    requests   INTEGER NOT NULL,
    PRIMARY KEY (session_id, day, attributed)
);

INSERT INTO temp._telemetry_split_request_totals (session_id, day, attributed, requests)
SELECT session_id, day, attributed, MAX(requests)
FROM telemetry_daily_split
GROUP BY session_id, day, attributed
HAVING MAX(requests) > 0;

UPDATE telemetry_link_tokens
SET requests = 0
WHERE "type" <> 'input';

UPDATE telemetry_link_tokens
SET requests = COALESCE((
    SELECT t.requests
    FROM temp._telemetry_link_request_totals AS t
    WHERE t.link_id = telemetry_link_tokens.link_id
      AND t.session_id = telemetry_link_tokens.session_id
      AND t.day = telemetry_link_tokens.day
), 0)
WHERE "type" = 'input';

INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests)
SELECT t.link_id, t.session_id, t.day, 'input', 0, t.requests
FROM temp._telemetry_link_request_totals AS t
WHERE NOT EXISTS (
    SELECT 1
    FROM telemetry_link_tokens AS x
    WHERE x.link_id = t.link_id
      AND x.session_id = t.session_id
      AND x.day = t.day
      AND x."type" = 'input'
);

DELETE FROM telemetry_link_tokens
WHERE tokens = 0 AND requests = 0;

UPDATE telemetry_daily_split
SET requests = 0
WHERE "type" <> 'input';

UPDATE telemetry_daily_split
SET requests = COALESCE((
    SELECT t.requests
    FROM temp._telemetry_split_request_totals AS t
    WHERE t.session_id = telemetry_daily_split.session_id
      AND t.day = telemetry_daily_split.day
      AND t.attributed = telemetry_daily_split.attributed
), 0)
WHERE "type" = 'input';

INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests)
SELECT t.session_id, t.day, t.attributed, 'input', 0, t.requests
FROM temp._telemetry_split_request_totals AS t
WHERE NOT EXISTS (
    SELECT 1
    FROM telemetry_daily_split AS x
    WHERE x.session_id = t.session_id
      AND x.day = t.day
      AND x.attributed = t.attributed
      AND x."type" = 'input'
);

DELETE FROM telemetry_daily_split
WHERE tokens = 0 AND requests = 0;

DROP TABLE IF EXISTS temp._telemetry_link_request_totals;
DROP TABLE IF EXISTS temp._telemetry_split_request_totals;
