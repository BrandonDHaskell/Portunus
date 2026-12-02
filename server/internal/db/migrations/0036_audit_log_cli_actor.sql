-- 0036: allow a "cli" actor in the audit log.
--
-- The break-glass `portunus-server admin reset-password` command runs on the
-- host with no console session; its audit entries name the operator's OS
-- account, not an admin user. SQLite cannot alter a CHECK constraint, so the
-- table is rebuilt. Nothing references audit_log, so dropping the old table
-- cannot cascade to other rows (the trap 0024 fell into); every row is
-- copied, and the 0035 indexes are recreated.
PRAGMA foreign_keys = ON;

CREATE TABLE audit_log_new (
  id             TEXT    PRIMARY KEY,
  occurred_at_ms INTEGER NOT NULL,
  actor_uuid     TEXT,
  actor_type     TEXT    NOT NULL DEFAULT 'system'
                         CHECK (actor_type IN ('admin', 'member', 'system', 'cli')),
  action         TEXT    NOT NULL,
  resource_type  TEXT,
  resource_id    TEXT,
  details        TEXT,
  ip_address     TEXT,
  result         TEXT    NOT NULL DEFAULT 'success' CHECK (result IN ('success', 'failure'))
);

INSERT INTO audit_log_new (id, occurred_at_ms, actor_uuid, actor_type, action,
                           resource_type, resource_id, details, ip_address, result)
SELECT id, occurred_at_ms, actor_uuid, actor_type, action,
       resource_type, resource_id, details, ip_address, result
FROM audit_log;

DROP TABLE audit_log;
ALTER TABLE audit_log_new RENAME TO audit_log;

CREATE INDEX IF NOT EXISTS idx_audit_log_time
  ON audit_log(occurred_at_ms, id);
CREATE INDEX IF NOT EXISTS idx_audit_log_actor_time
  ON audit_log(actor_uuid, occurred_at_ms, id);
CREATE INDEX IF NOT EXISTS idx_audit_log_action_time
  ON audit_log(action, occurred_at_ms, id);
CREATE INDEX IF NOT EXISTS idx_audit_log_resource_time
  ON audit_log(resource_type, resource_id, occurred_at_ms, id);
