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
, credential_id TEXT
  REFERENCES credentials(credential_id) ON DELETE SET NULL);
CREATE TABLE admin_users (
  uuid             TEXT    PRIMARY KEY,
  username         TEXT    NOT NULL UNIQUE,
  password_hash    TEXT    NOT NULL,
  must_change_pw   INTEGER NOT NULL DEFAULT 1 CHECK (must_change_pw IN (0,1)),
  created_at_ms    INTEGER NOT NULL,
  updated_at_ms    INTEGER NOT NULL,
  last_login_at_ms INTEGER
, role_id TEXT REFERENCES roles(role_id), enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)), expires_at_ms INTEGER);
CREATE TABLE "audit_log" (
  id             TEXT    PRIMARY KEY,
  occurred_at_ms INTEGER NOT NULL,
  actor_uuid     TEXT,
  actor_type     TEXT    NOT NULL DEFAULT 'system'
                         CHECK (actor_type IN ('admin', 'credential', 'system', 'cli')),
  action         TEXT    NOT NULL,
  resource_type  TEXT,
  resource_id    TEXT,
  details        TEXT,
  ip_address     TEXT,
  result         TEXT    NOT NULL DEFAULT 'success' CHECK (result IN ('success', 'failure'))
);
CREATE TABLE door_grants (
  grant_id               INTEGER PRIMARY KEY AUTOINCREMENT,
  credential_id          TEXT    NOT NULL REFERENCES credentials(credential_id) ON DELETE CASCADE,
  door_id                TEXT    NOT NULL REFERENCES doors(door_id),
  granted_at_ms          INTEGER NOT NULL,
  granted_by_uuid        TEXT,    -- the account that granted it
  granted_by_credential_id TEXT,  -- or the sponsor whose grant it copied at a PEU
  expires_at_ms          INTEGER,
  revoked_at_ms          INTEGER,
  revoked_by_uuid        TEXT,
  revoked_reason         TEXT    CHECK (revoked_reason IS NULL OR revoked_reason IN ('account', 'credential_archived', 'door_retired')),
  -- Weekly schedule (docs/credential_model_plan.md section 4.3). With
  -- schedule_applies = 0 the grant is open at all times. Days in ISO order;
  -- a day's start and duration are kept while the day is off.
  schedule_applies       INTEGER NOT NULL DEFAULT 0 CHECK (schedule_applies IN (0,1)),
  mon                    INTEGER NOT NULL DEFAULT 0 CHECK (mon IN (0,1)),
  mon_start_minute       INTEGER CHECK (mon_start_minute IS NULL OR mon_start_minute BETWEEN 0 AND 1439),
  mon_duration_minutes   INTEGER CHECK (mon_duration_minutes IS NULL OR mon_duration_minutes BETWEEN 1 AND 1440),
  tue                    INTEGER NOT NULL DEFAULT 0 CHECK (tue IN (0,1)),
  tue_start_minute       INTEGER CHECK (tue_start_minute IS NULL OR tue_start_minute BETWEEN 0 AND 1439),
  tue_duration_minutes   INTEGER CHECK (tue_duration_minutes IS NULL OR tue_duration_minutes BETWEEN 1 AND 1440),
  wed                    INTEGER NOT NULL DEFAULT 0 CHECK (wed IN (0,1)),
  wed_start_minute       INTEGER CHECK (wed_start_minute IS NULL OR wed_start_minute BETWEEN 0 AND 1439),
  wed_duration_minutes   INTEGER CHECK (wed_duration_minutes IS NULL OR wed_duration_minutes BETWEEN 1 AND 1440),
  thu                    INTEGER NOT NULL DEFAULT 0 CHECK (thu IN (0,1)),
  thu_start_minute       INTEGER CHECK (thu_start_minute IS NULL OR thu_start_minute BETWEEN 0 AND 1439),
  thu_duration_minutes   INTEGER CHECK (thu_duration_minutes IS NULL OR thu_duration_minutes BETWEEN 1 AND 1440),
  fri                    INTEGER NOT NULL DEFAULT 0 CHECK (fri IN (0,1)),
  fri_start_minute       INTEGER CHECK (fri_start_minute IS NULL OR fri_start_minute BETWEEN 0 AND 1439),
  fri_duration_minutes   INTEGER CHECK (fri_duration_minutes IS NULL OR fri_duration_minutes BETWEEN 1 AND 1440),
  sat                    INTEGER NOT NULL DEFAULT 0 CHECK (sat IN (0,1)),
  sat_start_minute       INTEGER CHECK (sat_start_minute IS NULL OR sat_start_minute BETWEEN 0 AND 1439),
  sat_duration_minutes   INTEGER CHECK (sat_duration_minutes IS NULL OR sat_duration_minutes BETWEEN 1 AND 1440),
  sun                    INTEGER NOT NULL DEFAULT 0 CHECK (sun IN (0,1)),
  sun_start_minute       INTEGER CHECK (sun_start_minute IS NULL OR sun_start_minute BETWEEN 0 AND 1439),
  sun_duration_minutes   INTEGER CHECK (sun_duration_minutes IS NULL OR sun_duration_minutes BETWEEN 1 AND 1440)
);
CREATE TABLE doors (
  door_id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  location TEXT,
  created_at_ms INTEGER NOT NULL,
  updated_at_ms INTEGER NOT NULL
, retired_at_ms INTEGER, retired_by_uuid TEXT);
CREATE TABLE credentials (
  credential_id         TEXT    PRIMARY KEY,
  credential_hash       BLOB    NOT NULL UNIQUE CHECK (length(credential_hash) = 32),
  lifecycle_state       TEXT    NOT NULL DEFAULT 'created'
                                CHECK (lifecycle_state IN
                                  ('created', 'pending_permission_assignment', 'active', 'inactive', 'archived')),
  inactive_reason       TEXT    CHECK (inactive_reason IS NULL OR inactive_reason IN ('hard_expiry', 'inactivity')),
  state_changed_at_ms   INTEGER NOT NULL DEFAULT 0,
  enabled               INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  expires_at_ms         INTEGER,
  inactivity_limit_days INTEGER,
  activated_at_ms       INTEGER,
  last_access_at_ms     INTEGER,
  created_at_ms         INTEGER NOT NULL,
  created_by_uuid       TEXT,
  sponsored_by_credential_id     TEXT,
  enrolled_at_module_id TEXT,
  archived_at_ms        INTEGER,
  archived_by_uuid      TEXT,
  restored_at_ms        INTEGER,
  restored_by_uuid      TEXT
);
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
CREATE INDEX idx_access_events_credential ON access_events(credential_id);
CREATE INDEX idx_access_events_module ON access_events(module_id);
CREATE INDEX idx_access_events_received
  ON access_events(received_at_ms);
CREATE INDEX idx_audit_log_action_time
  ON audit_log(action, occurred_at_ms, id);
CREATE INDEX idx_audit_log_actor_time
  ON audit_log(actor_uuid, occurred_at_ms, id);
CREATE INDEX idx_audit_log_resource_time
  ON audit_log(resource_type, resource_id, occurred_at_ms, id);
CREATE INDEX idx_audit_log_time
  ON audit_log(occurred_at_ms, id);
CREATE INDEX idx_door_grant_active
  ON door_grants(door_id, credential_id)
  WHERE revoked_at_ms IS NULL;
CREATE INDEX idx_door_grant_expires
  ON door_grants(expires_at_ms)
  WHERE revoked_at_ms IS NULL AND expires_at_ms IS NOT NULL;
CREATE UNIQUE INDEX uidx_door_grant_active_grant
  ON door_grants(credential_id, door_id)
  WHERE revoked_at_ms IS NULL;
CREATE INDEX idx_credential_access_state
  ON credentials(lifecycle_state, state_changed_at_ms);
CREATE INDEX idx_credential_access_state_expires
  ON credentials(expires_at_ms)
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
INSERT INTO roles (role_id, name, description, is_system, created_at_ms, updated_at_ms) VALUES ('operator', 'Operator', 'Day-to-day operations: provision credentials, grant and revoke module access.', 1, CAST(strftime('%s','now') AS INTEGER) * 1000, CAST(strftime('%s','now') AS INTEGER) * 1000);
INSERT INTO roles (role_id, name, description, is_system, created_at_ms, updated_at_ms) VALUES ('viewer', 'Viewer', 'Read-only access to credentials, modules, and audit log.', 1, CAST(strftime('%s','now') AS INTEGER) * 1000, CAST(strftime('%s','now') AS INTEGER) * 1000);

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
  ('admin', 'door_grant.grant', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door_grant.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'door_grant.revoke', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'credential.activate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'credential.archive', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'credential.disable', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'credential.edit', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'credential.enroll', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'credential.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'credential.reactivate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'credential.restore', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('admin', 'credential.view', CAST(strftime('%s','now') AS INTEGER) * 1000),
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
  ('operator', 'door_grant.grant', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'door_grant.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'door_grant.revoke', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'credential.activate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'credential.disable', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'credential.edit', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'credential.enroll', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'credential.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'credential.reactivate', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'credential.view', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'module.get', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('operator', 'module.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'audit_log.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'door.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'door_grant.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'credential.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'credential.view', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'module.get', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'module.list', CAST(strftime('%s','now') AS INTEGER) * 1000),
  ('viewer', 'role.list', CAST(strftime('%s','now') AS INTEGER) * 1000);
