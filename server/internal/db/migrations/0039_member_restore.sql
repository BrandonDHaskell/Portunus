-- 0039: reactivating and restoring members (docs/member_lifecycle_plan.md,
-- Phase 2).
--
-- Records who last restored an archived member and when, as roles have
-- (0037), and seeds the two permissions: member.reactivate (an inactive member
-- back to pending_permission_assignment) for admin and operator, and
-- member.restore (an archived member back, with the doors its last archiving
-- revoked) for admin only. Adds columns only; no row is removed.
PRAGMA foreign_keys = ON;

ALTER TABLE member_access ADD COLUMN restored_at_ms INTEGER;
ALTER TABLE member_access ADD COLUMN restored_by_uuid TEXT;

INSERT OR IGNORE INTO role_permissions (role_id, permission, granted_at_ms) VALUES
  ('admin',    'member.reactivate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'member.reactivate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin',    'member.restore',    CAST(strftime('%s','now') AS INTEGER) * 1000);
