-- 0003: the database enforces the credential lifecycle and keeps records
-- (audit DB-INT-01, DB-INT-03).
--
-- Until now only Go stopped an illegal state change (archived straight to
-- active, say) or a delete. These triggers refuse them for any writer,
-- including someone with SQL access. Each mirrors a rule the stores already
-- follow, so no Go path trips them.
PRAGMA foreign_keys = ON;

-- Allowed state changes (docs/database.md, Credential lifecycle states).
-- A write that keeps the state is always allowed.
CREATE TRIGGER IF NOT EXISTS trg_credentials_transition
BEFORE UPDATE OF lifecycle_state ON credentials
WHEN NEW.lifecycle_state <> OLD.lifecycle_state
 AND NOT (
      (OLD.lifecycle_state = 'created'
         AND NEW.lifecycle_state IN ('pending_permission_assignment', 'archived'))
   OR (OLD.lifecycle_state = 'pending_permission_assignment'
         AND NEW.lifecycle_state IN ('active', 'created', 'inactive', 'archived'))
   OR (OLD.lifecycle_state = 'active'
         AND NEW.lifecycle_state IN ('inactive', 'archived'))
   OR (OLD.lifecycle_state = 'inactive'
         AND NEW.lifecycle_state IN ('pending_permission_assignment', 'archived'))
   OR (OLD.lifecycle_state = 'archived'
         AND NEW.lifecycle_state IN ('pending_permission_assignment', 'created'))
 )
BEGIN
  SELECT RAISE(ABORT, 'credential state change not allowed');
END;

-- An inactive credential says why; no other state carries a reason.
CREATE TRIGGER IF NOT EXISTS trg_credentials_inactive_reason_insert
BEFORE INSERT ON credentials
WHEN (NEW.lifecycle_state = 'inactive') <> (NEW.inactive_reason IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'inactive_reason is set exactly when a credential is inactive');
END;

CREATE TRIGGER IF NOT EXISTS trg_credentials_inactive_reason_update
BEFORE UPDATE OF lifecycle_state, inactive_reason ON credentials
WHEN (NEW.lifecycle_state = 'inactive') <> (NEW.inactive_reason IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'inactive_reason is set exactly when a credential is inactive');
END;

-- A row written without its state time would read as 1970 to the inactivity
-- sweep and lapse at once: start its clock at creation instead.
UPDATE credentials SET state_changed_at_ms = created_at_ms WHERE state_changed_at_ms = 0;

CREATE TRIGGER IF NOT EXISTS trg_credentials_state_time
AFTER INSERT ON credentials
WHEN NEW.state_changed_at_ms = 0
BEGIN
  UPDATE credentials SET state_changed_at_ms = NEW.created_at_ms
   WHERE credential_id = NEW.credential_id;
END;

-- Nothing is deleted: credentials are archived, accounts archived or
-- expired, grants revoked.
CREATE TRIGGER IF NOT EXISTS trg_credentials_no_delete
BEFORE DELETE ON credentials
BEGIN
  SELECT RAISE(ABORT, 'credentials are archived, never deleted');
END;

CREATE TRIGGER IF NOT EXISTS trg_admin_users_no_delete
BEFORE DELETE ON admin_users
BEGIN
  SELECT RAISE(ABORT, 'console accounts are never deleted');
END;

CREATE TRIGGER IF NOT EXISTS trg_door_grants_no_delete
BEFORE DELETE ON door_grants
BEGIN
  SELECT RAISE(ABORT, 'door grants are revoked, never deleted');
END;

-- A revoked grant stays revoked: giving a door back makes a new grant row,
-- so each grant's history is kept.
CREATE TRIGGER IF NOT EXISTS trg_door_grants_revoke_permanent
BEFORE UPDATE OF revoked_at_ms ON door_grants
WHEN OLD.revoked_at_ms IS NOT NULL
 AND (NEW.revoked_at_ms IS NULL OR NEW.revoked_at_ms <> OLD.revoked_at_ms)
BEGIN
  SELECT RAISE(ABORT, 'a revoked grant cannot be changed back');
END;
