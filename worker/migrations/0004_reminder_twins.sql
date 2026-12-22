CREATE TABLE reminder_twins (twin_key TEXT PRIMARY KEY, reminder_key TEXT NOT NULL);

INSERT INTO reminder_twins (twin_key, reminder_key) SELECT twin_key, key FROM reminders WHERE twin_key IS NOT NULL ON CONFLICT(twin_key) DO NOTHING;

DROP INDEX reminders_by_twin_key;

ALTER TABLE reminders DROP COLUMN twin_key;
