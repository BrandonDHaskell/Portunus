-- 0005: console accounts are archived and restored, not disabled (audit
-- Q3, Q4).
--
-- An account gets the same archive and restore record a credential has,
-- and the separate enabled switch goes. An account that was disabled is
-- archived now, with a system admin_user.archived audit entry each. The
-- permission admin_user.archive replaces admin_user.disable for every role
-- that held it; the old rows stay as records and grant nothing.
PRAGMA foreign_keys = ON;

ALTER TABLE admin_users ADD COLUMN archived_at_ms   INTEGER;
ALTER TABLE admin_users ADD COLUMN archived_by_uuid TEXT;
ALTER TABLE admin_users ADD COLUMN restored_at_ms   INTEGER;
ALTER TABLE admin_users ADD COLUMN restored_by_uuid TEXT;

CREATE TEMP TABLE m0005_now AS
  SELECT CAST(strftime('%s','now') AS INTEGER) * 1000 AS ms;

INSERT INTO audit_log (id, occurred_at_ms, actor_type, action, resource_type, resource_id, details, result)
SELECT lower(hex(randomblob(4))) || '-' || lower(hex(randomblob(2))) || '-4' ||
       substr(lower(hex(randomblob(2))), 2) || '-' ||
       substr('89ab', (abs(random()) % 4) + 1, 1) || substr(lower(hex(randomblob(2))), 2) || '-' ||
       lower(hex(randomblob(6))),
       (SELECT ms FROM m0005_now), 'system', 'admin_user.archived', 'admin_user', uuid,
       json_object('reason', 'disabled_becomes_archived', 'migration', 5), 'success'
  FROM admin_users WHERE enabled = 0;

UPDATE admin_users
   SET archived_at_ms = (SELECT ms FROM m0005_now),
       updated_at_ms  = (SELECT ms FROM m0005_now)
 WHERE enabled = 0;

INSERT OR IGNORE INTO role_permissions (role_id, permission, granted_at_ms)
SELECT role_id, 'admin_user.archive', (SELECT ms FROM m0005_now)
  FROM role_permissions WHERE permission = 'admin_user.disable';

DROP TABLE m0005_now;

ALTER TABLE admin_users DROP COLUMN enabled;
