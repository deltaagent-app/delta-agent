-- A person's own timezone: the IANA zone Agent Work sources ranges and
-- Insights weeks are cut in for them. Empty follows the zone of the
-- browser they use.
ALTER TABLE app_user ADD COLUMN timezone TEXT NOT NULL DEFAULT '';
