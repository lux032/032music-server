-- Persist user timezone for Daily Music Discovery so scheduled runs,
-- edition dates, shared daily quotas, and future-release cutoffs align with
-- the user's local calendar day instead of UTC.
ALTER TABLE daily_discovery_settings
  ADD COLUMN tz_offset_minutes INTEGER CHECK(tz_offset_minutes IS NULL OR tz_offset_minutes BETWEEN -720 AND 840);
ALTER TABLE daily_discovery_settings
  ADD COLUMN timezone_name TEXT NOT NULL DEFAULT '';
