ALTER TABLE sessions ADD COLUMN retired_at DATETIME;
ALTER TABLE sessions ADD COLUMN retired_by INTEGER;
ALTER TABLE sessions ADD COLUMN handed_over_to INTEGER;
ALTER TABLE sessions ADD COLUMN last_call_at DATETIME;
ALTER TABLE sessions ADD COLUMN offline_since DATETIME;
