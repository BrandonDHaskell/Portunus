-- 0001: baseline schema.
-- Replaces migrations 0001-0040: the database starts fresh (see docs/credential_model_plan.md).
PRAGMA foreign_keys = ON;

CREATE TABLE "access_events" (
  access_event_id INTEGER PRIMARY KEY AUTOINCREMENT,

  module_id TEXT NOT NULL REFERENCES modules(module_id) ON DELETE CASCADE,
  door_id   TEXT REFERENCES doors(door_id) ON DELETE SET NULL,

  received_at_ms  INTEGER NOT NULL,
  requested_at_ms INTEGER,
  door_closed     INTEGER CHECK (door_closed IN (0,1)),

  credential_hash BLOB
    CHECK (credential_hash IS NULL OR length(credential_hash) = 32),

  decision_granted INTEGER NOT NULL CHECK (decision_granted IN (0,1)),
  decision_reason  TEXT NOT NULL,

  policy_version INTEGER,
  decided_at_ms  INTEGER NOT NULL
, member_uuid TEXT
  REFERENCES member_access(uuid) ON DELETE SET NULL);
CREATE TABLE admin_users (
  uuid             TEXT    PRIMARY KEY,
  username         TEXT    NOT NULL UNIQUE,
  password_hash    TEXT    NOT NULL,
  must_change_pw   INTEGER NOT NULL DEFAULT 1 CHECK (must_change_pw IN (0,1)),
  created_at_ms    INTEGER NOT NULL,
  updated_at_ms    INTEGER NOT NULL,
  last_login_at_ms INTEGER
, role_id TEXT REFERENCES roles(role_id), enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)), expires_at_ms INTEGER, member_uuid TEXT
  REFERENCES member_access(uuid) ON DELETE SET NULL);
CREATE TABLE "audit_log" (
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
CREATE TABLE door_authorizations (
  authorization_id INTEGER PRIMARY KEY AUTOINCREMENT,
  member_uuid      TEXT    NOT NULL REFERENCES member_access(uuid) ON DELETE CASCADE,
  door_id          TEXT    NOT NULL REFERENCES doors(door_id),
  granted_at_ms    INTEGER NOT NULL,
  granted_by_uuid  TEXT,
  expires_at_ms    INTEGER,
  revoked_at_ms    INTEGER,
  revoked_by_uuid  TEXT
, revoked_reason TEXT
  CHECK (revoked_reason IS NULL OR revoked_reason IN ('account', 'member_archived', 'door_retired')));
CREATE TABLE doors (
  door_id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  location TEXT,
  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL
, retired_at_ms INTEGER, retired_by_uuid TEXT);
CREATE TABLE "member_access" (
  uuid                  TEXT    PRIMARY KEY,
  credential_hash       BLOB    UNIQUE
                                CHECK (credential_hash IS NULL OR length(credential_hash) = 32),
  status                TEXT    NOT NULL DEFAULT 'active'
                                CHECK (status IN ('active','suspended','expired','archived')),
  enabled               INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  expires_at_ms         INTEGER,
  inactivity_limit_days INTEGER,
  activated_at_ms       INTEGER,
  last_access_at_ms     INTEGER,
  created_at_ms         INTEGER NOT NULL,
  created_by_uuid       TEXT,
  promoted_from_uuid    TEXT,
  provisioning_status   TEXT    NOT NULL DEFAULT 'active'
                                CHECK (provisioning_status IN
                                  ('pending_authorization','active','incomplete')),
  archived_at_ms        INTEGER,
  archived_by_uuid      TEXT
, label TEXT
  CHECK (label IS NULL OR (length(label) BETWEEN 1 AND 100)), lifecycle_state TEXT NOT NULL DEFAULT 'created'
  CHECK (lifecycle_state IN
    ('created', 'pending_permission_assignment', 'active', 'inactive', 'archived')), inactive_reason TEXT
  CHECK (inactive_reason IS NULL OR inactive_reason IN ('hard_expiry', 'inactivity')), state_changed_at_ms INTEGER NOT NULL DEFAULT 0, sponsored_by_uuid TEXT, enrolled_at_module_id TEXT, restored_at_ms INTEGER, restored_by_uuid TEXT);
CREATE TABLE module_heartbeats (
  heartbeat_id INTEGER PRIMARY KEY AUTOINCREMENT,
  module_id TEXT NOT NULL REFERENCES modules(module_id) ON DELETE CASCADE,

  received_at_ms INTEGER NOT NULL,

  seq INTEGER,
  uptime_ms INTEGER,
  fw_version TEXT,
  wifi_rssi INTEGER,
  strike_unlocked INTEGER CHECK (strike_unlocked IN (0,1)),
  ip TEXT
, free_heap_bytes INTEGER, door_closed INTEGER CHECK (door_closed IN (0,1)), reader_ok INTEGER CHECK (reader_ok IN (0,1)), strike_ok INTEGER CHECK (strike_ok IN (0,1)), dropped_events INTEGER);
CREATE TABLE modules (
  module_id TEXT PRIMARY KEY,
  door_id TEXT REFERENCES doors(door_id) ON DELETE SET NULL,

  display_name TEXT,
  enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  commissioned_at_ms INTEGER,
  revoked_at_ms INTEGER,

  last_seen_at_ms INTEGER,
  last_ip TEXT,
  last_fw_version TEXT,
  last_wifi_rssi INTEGER,
  last_strike_unlocked INTEGER CHECK (last_strike_unlocked IN (0,1)),

  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL
, module_type TEXT NOT NULL DEFAULT 'access_control_unit'
  CHECK (module_type IN ('access_control_unit', 'provisioning_enrollment_unit')), location TEXT);
CREATE TABLE role_permissions (
  role_id       TEXT    NOT NULL REFERENCES roles(role_id) ON DELETE CASCADE,
  permission    TEXT    NOT NULL,
  granted_at_ms INTEGER NOT NULL,
  PRIMARY KEY (role_id, permission)
);
CREATE TABLE "roles" (
  role_id       TEXT    PRIMARY KEY,
  name          TEXT    NOT NULL UNIQUE,
  description   TEXT,
  is_system     INTEGER NOT NULL DEFAULT 0 CHECK (is_system IN (0,1)),
  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL
, archived_at_ms   INTEGER, archived_by_uuid TEXT, restored_at_ms   INTEGER, restored_by_uuid TEXT);
CREATE TABLE sessions (
  session_id    TEXT    PRIMARY KEY,
  admin_uuid    TEXT    NOT NULL REFERENCES admin_users(uuid) ON DELETE CASCADE,
  created_at_ms INTEGER NOT NULL,
  expires_at_ms INTEGER NOT NULL
);
CREATE INDEX idx_access_credential_time
  ON access_events(credential_hash, received_at_ms);
CREATE INDEX idx_access_events_door   ON access_events(door_id);
CREATE INDEX idx_access_events_member ON access_events(member_uuid);
CREATE INDEX idx_access_events_module ON access_events(module_id);
CREATE INDEX idx_access_events_received
  ON access_events(received_at_ms);
CREATE UNIQUE INDEX uidx_admin_users_member_uuid
  ON admin_users(member_uuid) WHERE member_uuid IS NOT NULL;
CREATE INDEX idx_audit_log_action_time
  ON audit_log(action, occurred_at_ms, id);
CREATE INDEX idx_audit_log_actor_time
  ON audit_log(actor_uuid, occurred_at_ms, id);
CREATE INDEX idx_audit_log_resource_time
  ON audit_log(resource_type, resource_id, occurred_at_ms, id);
CREATE INDEX idx_audit_log_time
  ON audit_log(occurred_at_ms, id);
CREATE INDEX idx_door_auth_active
  ON door_authorizations(door_id, member_uuid)
  WHERE revoked_at_ms IS NULL;
CREATE INDEX idx_door_auth_expires
  ON door_authorizations(expires_at_ms)
  WHERE revoked_at_ms IS NULL AND expires_at_ms IS NOT NULL;
CREATE UNIQUE INDEX uidx_door_auth_active_grant
  ON door_authorizations(member_uuid, door_id)
  WHERE revoked_at_ms IS NULL;
CREATE INDEX idx_member_access_state
  ON member_access(lifecycle_state, state_changed_at_ms);
CREATE INDEX idx_member_access_state_expires
  ON member_access(expires_at_ms)
  WHERE lifecycle_state IN ('active', 'pending_permission_assignment')
    AND expires_at_ms IS NOT NULL;
CREATE INDEX idx_heartbeats_module_time
  ON module_heartbeats(module_id, received_at_ms);
CREATE INDEX idx_heartbeats_time
  ON module_heartbeats(received_at_ms);
CREATE INDEX idx_modules_last_seen
  ON modules(last_seen_at_ms);
CREATE INDEX idx_role_permissions_role
  ON role_permissions(role_id);
CREATE INDEX idx_sessions_admin_uuid ON sessions(admin_uuid);
CREATE INDEX idx_sessions_expires    ON sessions(expires_at_ms);
CREATE TRIGGER trg_admin_users_role_not_archived_insert
BEFORE INSERT ON admin_users
WHEN EXISTS (SELECT 1 FROM roles WHERE role_id = NEW.role_id AND archived_at_ms IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'an archived role cannot be assigned');
END;
CREATE TRIGGER trg_admin_users_role_not_archived_update
BEFORE UPDATE OF role_id ON admin_users
WHEN NEW.role_id IS NOT OLD.role_id
 AND EXISTS (SELECT 1 FROM roles WHERE role_id = NEW.role_id AND archived_at_ms IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'an archived role cannot be assigned');
END;
CREATE TRIGGER trg_doors_no_delete
BEFORE DELETE ON doors
BEGIN
  SELECT RAISE(ABORT, 'doors are permanent: retire instead of delete');
END;
CREATE TRIGGER trg_doors_retire_permanent
BEFORE UPDATE OF retired_at_ms ON doors
WHEN OLD.retired_at_ms IS NOT NULL AND NEW.retired_at_ms IS NULL
BEGIN
  SELECT RAISE(ABORT, 'door retirement is permanent');
END;
CREATE TRIGGER trg_member_access_old_status_insert
BEFORE INSERT ON member_access
WHEN NEW.status <> 'active' OR NEW.provisioning_status <> 'active'
BEGIN
  SELECT RAISE(ABORT, 'member_access.status and provisioning_status are retired; write lifecycle_state');
END;
CREATE TRIGGER trg_member_access_old_status_update
BEFORE UPDATE OF status, provisioning_status ON member_access
WHEN NEW.status IS NOT OLD.status OR NEW.provisioning_status IS NOT OLD.provisioning_status
BEGIN
  SELECT RAISE(ABORT, 'member_access.status and provisioning_status are retired; write lifecycle_state');
END;
CREATE TRIGGER trg_modules_binding_fixed
BEFORE UPDATE OF door_id, module_type ON modules
WHEN OLD.commissioned_at_ms IS NOT NULL
 AND (OLD.door_id IS NOT NEW.door_id OR OLD.module_type IS NOT NEW.module_type)
BEGIN
  SELECT RAISE(ABORT, 'a commissioned module keeps its door and type');
END;
CREATE TRIGGER trg_modules_no_delete
BEFORE DELETE ON modules
BEGIN
  SELECT RAISE(ABORT, 'modules are permanent: revoke instead of delete');
END;
CREATE TRIGGER trg_modules_revoke_permanent
BEFORE UPDATE OF revoked_at_ms, enabled ON modules
WHEN OLD.revoked_at_ms IS NOT NULL
 AND (NEW.revoked_at_ms IS NULL OR NEW.enabled = 1)
BEGIN
  SELECT RAISE(ABORT, 'module revocation is permanent');
END;
CREATE TRIGGER trg_roles_archive_guard
BEFORE UPDATE OF archived_at_ms ON roles
WHEN NEW.archived_at_ms IS NOT NULL AND OLD.archived_at_ms IS NULL
 AND (OLD.is_system = 1 OR EXISTS (SELECT 1 FROM admin_users WHERE role_id = OLD.role_id))
BEGIN
  SELECT RAISE(ABORT, 'a system role, or a role an account holds, cannot be archived');
END;
CREATE TRIGGER trg_roles_no_delete
BEFORE DELETE ON roles
BEGIN
  SELECT RAISE(ABORT, 'roles are permanent: archive instead of delete');
END;

-- Default console roles and their permissions.
INSERT INTO roles (role_id, name, description, is_system, created_at_ms, updated_at_ms) VALUES ('admin', 'Administrator', 'Full system access. All permissions granted.', 1, CAST(strftime('%s','now') AS INTEGER) * 1000, CAST(strftime('%s','now') AS INTEGER) * 1000);
INSERT INTO roles (role_id, name, description, is_system, created_at_ms, updated_at_ms) VALUES ('operator', 'Operator', 'Day-to-day operations: provision members, grant and revoke module access.', 1, CAST(strftime('%s','now') AS INTEGER) * 1000, CAST(strftime('%s','now') AS INTEGER) * 1000);
INSERT INTO roles (role_id, name, description, is_system, created_at_ms, updated_at_ms) VALUES ('viewer', 'Viewer', 'Read-only access to members, modules, and audit log.', 1, CAST(strftime('%s','now') AS INTEGER) * 1000, CAST(strftime('%s','now') AS INTEGER) * 1000);

INSERT INTO role_permissions (role_id, permission, granted_at_ms) VALUES
  ('admin', 'access_log.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'admin_user.create', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'admin_user.disable', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'admin_user.edit', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'admin_user.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'audit_log.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door.register', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door.retire', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door_auth.grant_any', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door_auth.grant_held', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door_auth.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door_auth.revoke_any', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door_auth.revoke_held', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'member.activate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'member.archive', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'member.disable', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'member.edit', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'member.enroll', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'member.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'member.reactivate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'member.restore', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'member.view', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'module.edit', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'module.get', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'module.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'module.register', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'module.revoke', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'role.archive', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'role.assign_permissions', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'role.create', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'role.edit', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'role.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'access_log.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'audit_log.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'door.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'door_auth.grant_held', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'door_auth.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'door_auth.revoke_held', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'member.activate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'member.disable', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'member.edit', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'member.enroll', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'member.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'member.reactivate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'member.view', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'module.get', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'module.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'audit_log.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'door.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'door_auth.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'member.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'member.view', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'module.get', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'module.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'role.list', CAST(strftime('%s','now') AS INTEGER) * 1000);
