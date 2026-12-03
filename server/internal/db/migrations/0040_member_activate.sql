-- 0040: activating a member from an account (docs/member_lifecycle_plan.md,
-- section 4.2).
--
-- A pending_permission_assignment member becomes active at its first
-- successful scan. An account with member.activate can also do it, so a new
-- database can have its first sponsor without a scan at a door. Seeds the
-- permission for admin and operator; no schema change, no row removed.
PRAGMA foreign_keys = ON;

INSERT OR IGNORE INTO role_permissions (role_id, permission, granted_at_ms) VALUES
  ('admin',    'member.activate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'member.activate', CAST(strftime('%s','now') AS INTEGER) * 1000);
