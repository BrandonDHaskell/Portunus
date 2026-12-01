-- 0030: access is granted per door, not per module; modules and doors are
-- permanent.
--
-- A member's grant used to name a module, so moving a module to another door
-- moved who could open that door. Grants now name the door, and a module's
-- door is fixed once it is commissioned. Revoking a module and retiring a door
-- are permanent, rows are never deleted, so an ID can never be reused and the
-- access_events / module_heartbeats history (ON DELETE CASCADE from modules)
-- is never lost.

PRAGMA foreign_keys = ON;

-- ── doors: retire instead of delete ─────────────────────────────────────────
ALTER TABLE doors ADD COLUMN retired_at_ms INTEGER;
ALTER TABLE doors ADD COLUMN retired_by_uuid TEXT;

-- ── modules: PEUs carry a human location instead of a door ─────────────────
ALTER TABLE modules ADD COLUMN location TEXT;

UPDATE modules
SET location = COALESCE(
      NULLIF(TRIM(location), ''),
      (SELECT d.name || CASE WHEN COALESCE(TRIM(d.location), '') <> ''
                             THEN ' (' || d.location || ')' ELSE '' END
         FROM doors d WHERE d.door_id = modules.door_id)),
    door_id = NULL
WHERE module_type = 'provisioning_enrollment_unit';

-- ── door_authorizations ─────────────────────────────────────────────────────
-- Same shape as module_authorizations, keyed by door. No time_restriction:
-- it was stored but never enforced, so carrying it forward would read as a
-- restriction while granting at all hours. No ON DELETE CASCADE: doors are
-- never deleted.
CREATE TABLE IF NOT EXISTS door_authorizations (
  authorization_id INTEGER PRIMARY KEY AUTOINCREMENT,
  member_uuid      TEXT    NOT NULL REFERENCES member_access(uuid) ON DELETE CASCADE,
  door_id          TEXT    NOT NULL REFERENCES doors(door_id),
  granted_at_ms    INTEGER NOT NULL,
  granted_by_uuid  TEXT,
  expires_at_ms    INTEGER,
  revoked_at_ms    INTEGER,
  revoked_by_uuid  TEXT
);

CREATE UNIQUE INDEX IF NOT EXISTS uidx_door_auth_active_grant
  ON door_authorizations(member_uuid, door_id)
  WHERE revoked_at_ms IS NULL;

CREATE INDEX IF NOT EXISTS idx_door_auth_active
  ON door_authorizations(door_id, member_uuid)
  WHERE revoked_at_ms IS NULL;

CREATE INDEX IF NOT EXISTS idx_door_auth_expires
  ON door_authorizations(expires_at_ms)
  WHERE revoked_at_ms IS NULL AND expires_at_ms IS NOT NULL;

-- Carry history across. Every grant on a module that has a door becomes a
-- grant on that door. Of the active grants a member held on several modules
-- of one door, the longest-lived one stays active (no expiry beats any
-- expiry, then the earliest grant) and the rest are recorded as revoked.
-- An active grant with a time_restriction is recorded as revoked: it was
-- never enforced, so it must not silently become an unrestricted grant.
-- Grants on modules with no door (including PEUs, cleared above) have no
-- door to move to and are dropped.
INSERT INTO door_authorizations(
  member_uuid, door_id, granted_at_ms, granted_by_uuid,
  expires_at_ms, revoked_at_ms, revoked_by_uuid
)
SELECT member_uuid, door_id, granted_at_ms, granted_by_uuid, expires_at_ms,
       CASE WHEN revoked_at_ms IS NOT NULL THEN revoked_at_ms
            WHEN restricted OR rnk > 1 THEN CAST(strftime('%s','now') AS INTEGER) * 1000
            ELSE NULL END,
       revoked_by_uuid
FROM (
  SELECT ma.member_uuid, m.door_id, ma.granted_at_ms, ma.granted_by_uuid,
         ma.expires_at_ms, ma.revoked_at_ms, ma.revoked_by_uuid,
         COALESCE(TRIM(ma.time_restriction), '') <> '' AS restricted,
         CASE WHEN ma.revoked_at_ms IS NULL
                   AND COALESCE(TRIM(ma.time_restriction), '') = ''
              THEN ROW_NUMBER() OVER (
                     PARTITION BY ma.member_uuid, m.door_id,
                                  ma.revoked_at_ms IS NULL
                                  AND COALESCE(TRIM(ma.time_restriction), '') = ''
                     ORDER BY ma.expires_at_ms IS NULL DESC,
                              ma.expires_at_ms DESC,
                              ma.granted_at_ms ASC,
                              ma.authorization_id ASC)
              ELSE 1 END AS rnk
  FROM module_authorizations ma
  JOIN modules m ON m.module_id = ma.module_id
  WHERE m.door_id IS NOT NULL
)
ORDER BY granted_at_ms, member_uuid;

DROP TABLE module_authorizations;

-- ── permissions ─────────────────────────────────────────────────────────────
UPDATE OR IGNORE role_permissions SET permission = 'door_auth.grant_held'  WHERE permission = 'module_auth.grant_held';
UPDATE OR IGNORE role_permissions SET permission = 'door_auth.grant_any'   WHERE permission = 'module_auth.grant_any';
UPDATE OR IGNORE role_permissions SET permission = 'door_auth.revoke_held' WHERE permission = 'module_auth.revoke_held';
UPDATE OR IGNORE role_permissions SET permission = 'door_auth.revoke_any'  WHERE permission = 'module_auth.revoke_any';
UPDATE OR IGNORE role_permissions SET permission = 'door_auth.list'        WHERE permission = 'module_auth.list';
UPDATE OR IGNORE role_permissions SET permission = 'door.retire'           WHERE permission = 'door.delete';

-- Editing a module's display name and location; held by whoever could
-- register (commission) modules.
INSERT OR IGNORE INTO role_permissions(role_id, permission, granted_at_ms)
SELECT role_id, 'module.edit', CAST(strftime('%s','now') AS INTEGER) * 1000
FROM role_permissions WHERE permission = 'module.register';

DELETE FROM role_permissions
WHERE permission IN ('module_auth.grant_held', 'module_auth.grant_any',
                     'module_auth.revoke_held', 'module_auth.revoke_any',
                     'module_auth.list', 'door.delete', 'module.delete');

-- ── permanence, enforced by the database as well as the service ────────────
CREATE TRIGGER IF NOT EXISTS trg_modules_no_delete
BEFORE DELETE ON modules
BEGIN
  SELECT RAISE(ABORT, 'modules are permanent: revoke instead of delete');
END;

CREATE TRIGGER IF NOT EXISTS trg_doors_no_delete
BEFORE DELETE ON doors
BEGIN
  SELECT RAISE(ABORT, 'doors are permanent: retire instead of delete');
END;

CREATE TRIGGER IF NOT EXISTS trg_modules_binding_fixed
BEFORE UPDATE OF door_id, module_type ON modules
WHEN OLD.commissioned_at_ms IS NOT NULL
 AND (OLD.door_id IS NOT NEW.door_id OR OLD.module_type IS NOT NEW.module_type)
BEGIN
  SELECT RAISE(ABORT, 'a commissioned module keeps its door and type');
END;

CREATE TRIGGER IF NOT EXISTS trg_modules_revoke_permanent
BEFORE UPDATE OF revoked_at_ms, enabled ON modules
WHEN OLD.revoked_at_ms IS NOT NULL
 AND (NEW.revoked_at_ms IS NULL OR NEW.enabled = 1)
BEGIN
  SELECT RAISE(ABORT, 'module revocation is permanent');
END;

CREATE TRIGGER IF NOT EXISTS trg_doors_retire_permanent
BEFORE UPDATE OF retired_at_ms ON doors
WHEN OLD.retired_at_ms IS NOT NULL AND NEW.retired_at_ms IS NULL
BEGIN
  SELECT RAISE(ABORT, 'door retirement is permanent');
END;
