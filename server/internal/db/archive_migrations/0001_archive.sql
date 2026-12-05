-- Archive 0001: a yearly log archive file (docs/log_archive_plan.md 4.2).
--
-- Each table has the main table's columns, keyed by the original key, plus
-- when and by which run a row arrived. No foreign keys: a file stands on its
-- own, and modules, doors and credentials are referenced by ID as text. Rows
-- are only ever added (trigger), so an archive keeps what it receives.
CREATE TABLE IF NOT EXISTS access_events (
  access_event_id  INTEGER PRIMARY KEY,
  module_id        TEXT    NOT NULL,
  door_id          TEXT,
  received_at_ms   INTEGER NOT NULL,
  requested_at_ms  INTEGER,
  door_closed      INTEGER,
  credential_hash  BLOB,
  decision_granted INTEGER NOT NULL,
  decision_reason  TEXT    NOT NULL,
  decided_at_ms    INTEGER NOT NULL,
  credential_id    TEXT,
  archived_at_ms   INTEGER NOT NULL,
  archive_run      TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_access_events_received ON access_events(received_at_ms);

CREATE TABLE IF NOT EXISTS audit_log (
  id             TEXT    PRIMARY KEY,
  occurred_at_ms INTEGER NOT NULL,
  actor_uuid     TEXT,
  actor_type     TEXT    NOT NULL,
  action         TEXT    NOT NULL,
  resource_type  TEXT,
  resource_id    TEXT,
  details        TEXT,
  ip_address     TEXT,
  result         TEXT    NOT NULL,
  archived_at_ms INTEGER NOT NULL,
  archive_run    TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_log_occurred ON audit_log(occurred_at_ms);

CREATE TRIGGER IF NOT EXISTS trg_archive_access_no_delete BEFORE DELETE ON access_events
BEGIN SELECT RAISE(ABORT, 'an archive keeps what it receives'); END;
CREATE TRIGGER IF NOT EXISTS trg_archive_access_no_update BEFORE UPDATE ON access_events
BEGIN SELECT RAISE(ABORT, 'an archive keeps what it receives'); END;
CREATE TRIGGER IF NOT EXISTS trg_archive_audit_no_delete BEFORE DELETE ON audit_log
BEGIN SELECT RAISE(ABORT, 'an archive keeps what it receives'); END;
CREATE TRIGGER IF NOT EXISTS trg_archive_audit_no_update BEFORE UPDATE ON audit_log
BEGIN SELECT RAISE(ABORT, 'an archive keeps what it receives'); END;
