ALTER TABLE reminders ADD COLUMN twin_key TEXT;

CREATE INDEX reminders_by_twin_key ON reminders (twin_key) WHERE twin_key IS NOT NULL;
