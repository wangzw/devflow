ALTER TABLE external_issues ADD COLUMN type TEXT NOT NULL DEFAULT '';
ALTER TABLE external_issues ADD COLUMN created_at TEXT;
