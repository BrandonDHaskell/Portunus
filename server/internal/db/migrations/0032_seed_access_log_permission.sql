-- 0032: seed access_log.list for the admin and operator roles.
--
-- The access log records where people went and when they were turned away,
-- which is more sensitive than the admin audit trail, so it has its own
-- permission and the viewer role does not get it.
--
-- INSERT OR IGNORE is idempotent: safe to re-apply.

INSERT OR IGNORE INTO role_permissions (role_id, permission, granted_at_ms) VALUES
  ('admin',    'access_log.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'access_log.list', CAST(strftime('%s','now') AS INTEGER) * 1000);
