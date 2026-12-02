-- 0031: index access_events by time.
--
-- The 0016 rebuild of access_events kept only idx_access_credential_time, so
-- any query by time (the dashboard's denials in the last 24 hours, and the
-- access log in general) scanned the whole table. The table only grows:
-- events are never deleted.
PRAGMA foreign_keys = ON;

CREATE INDEX IF NOT EXISTS idx_access_events_received
  ON access_events(received_at_ms);
