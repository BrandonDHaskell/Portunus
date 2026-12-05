-- 0008: console-editable settings (log archive plan, phase 1).
--
-- The first one is the nightly jobs' start time. A setting with no row has
-- its default. Changing one is audited as settings.update with the old and
-- new values.
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS settings (
  key             TEXT    PRIMARY KEY,
  value           TEXT    NOT NULL,
  updated_at_ms   INTEGER NOT NULL,
  updated_by_uuid TEXT
);

CREATE TRIGGER IF NOT EXISTS trg_settings_no_delete
BEFORE DELETE ON settings
BEGIN
  SELECT RAISE(ABORT, 'settings are changed, never deleted');
END;

-- settings.view: admin and operator; settings.edit: admin only.
DROP TRIGGER IF EXISTS trg_role_permissions_known;
CREATE TRIGGER trg_role_permissions_known
BEFORE INSERT ON role_permissions
WHEN NEW.permission NOT IN (
  'module.list', 'module.get', 'module.register', 'module.revoke', 'module.edit',
  'door.list', 'door.register', 'door.retire',
  'admin_user.create', 'admin_user.list', 'admin_user.edit', 'admin_user.archive', 'admin_user.reset_password',
  'role.list', 'role.create', 'role.edit', 'role.archive', 'role.assign_permissions',
  'credential.enroll', 'credential.list', 'credential.view', 'credential.edit', 'credential.archive',
  'credential.reactivate', 'credential.restore', 'credential.activate',
  'door_grant.grant', 'door_grant.revoke', 'door_grant.list',
  'audit_log.list', 'access_log.list',
  'settings.view', 'settings.edit'
)
BEGIN
  SELECT RAISE(ABORT, 'unknown permission');
END;

INSERT OR IGNORE INTO role_permissions (role_id, permission, granted_at_ms) VALUES
  ('admin',    'settings.view', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin',    'settings.edit', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'settings.view', CAST(strftime('%s','now') AS INTEGER) * 1000);
