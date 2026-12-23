INSERT OR IGNORE INTO external_ci_carried
    (project_id, "commit", created_at, announced, listing, list_failed_at, list_failures)
SELECT project_id, "commit", COALESCE(created_at, ''), announced, '', NULL, 0
FROM external_target_ci
WHERE finished_at IS NULL OR finished_at = '';

INSERT OR IGNORE INTO external_ci_tracked
    (project_id, "run", "commit", created_at, tracked_at, last_read_at)
SELECT project_id, "run", "commit", COALESCE(created_at, ''), NULL, NULL
FROM external_target_ci
WHERE (finished_at IS NULL OR finished_at = '') AND "run" > 0;
