-- 0035: index the audit log for the audit log viewer.
--
-- The viewer pages newest first on (occurred_at_ms, id): time orders the
-- entries and the id breaks ties (new ids are time-ordered UUIDv7). The 0021
-- indexes covered one column each, so every filtered page sorted all of its
-- matches. These end in (occurred_at_ms, id), so a filtered page, and the
-- unfiltered one, is read from its index already in order.
PRAGMA foreign_keys = ON;

DROP INDEX IF EXISTS idx_audit_log_occurred;
DROP INDEX IF EXISTS idx_audit_log_actor;
DROP INDEX IF EXISTS idx_audit_log_action;
DROP INDEX IF EXISTS idx_audit_log_resource;

CREATE INDEX IF NOT EXISTS idx_audit_log_time
  ON audit_log(occurred_at_ms, id);
CREATE INDEX IF NOT EXISTS idx_audit_log_actor_time
  ON audit_log(actor_uuid, occurred_at_ms, id);
CREATE INDEX IF NOT EXISTS idx_audit_log_action_time
  ON audit_log(action, occurred_at_ms, id);
CREATE INDEX IF NOT EXISTS idx_audit_log_resource_time
  ON audit_log(resource_type, resource_id, occurred_at_ms, id);
