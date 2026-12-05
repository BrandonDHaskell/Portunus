-- 0007: storage hardening (audit phase 5).
--
-- The door decision looks up a credential's newest grant on a door, revoked
-- or not, so it can say authorization_revoked. The grant indexes are all
-- partial (active rows only), so that lookup read every grant ever made, and
-- grants are never deleted (DB-OPS-01). These serve it and the per-credential
-- and per-door grant lists.
PRAGMA foreign_keys = ON;

CREATE INDEX IF NOT EXISTS idx_door_grant_credential_door_time
  ON door_grants(credential_id, door_id, granted_at_ms DESC, grant_id DESC);
CREATE INDEX IF NOT EXISTS idx_door_grant_door_time
  ON door_grants(door_id, granted_at_ms DESC, grant_id DESC);

-- A role can be given only a permission this server defines
-- (internal/portunus/permissions, All()). Rows for retired permissions stay
-- as records. A migration that adds a permission recreates this trigger with
-- it (DB-INT-05).
CREATE TRIGGER IF NOT EXISTS trg_role_permissions_known
BEFORE INSERT ON role_permissions
WHEN NEW.permission NOT IN (
  'module.list', 'module.get', 'module.register', 'module.revoke', 'module.edit',
  'door.list', 'door.register', 'door.retire',
  'admin_user.create', 'admin_user.list', 'admin_user.edit', 'admin_user.archive', 'admin_user.reset_password',
  'role.list', 'role.create', 'role.edit', 'role.archive', 'role.assign_permissions',
  'credential.enroll', 'credential.list', 'credential.view', 'credential.edit', 'credential.archive',
  'credential.reactivate', 'credential.restore', 'credential.activate',
  'door_grant.grant', 'door_grant.revoke', 'door_grant.list',
  'audit_log.list', 'access_log.list'
)
BEGIN
  SELECT RAISE(ABORT, 'unknown permission');
END;

-- Never written or read since the credential model reset (DB-INT-06).
ALTER TABLE access_events DROP COLUMN policy_version;
