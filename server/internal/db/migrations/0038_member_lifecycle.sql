-- 0038: member lifecycle states (docs/member_lifecycle_plan.md, Phase 1).
--
-- A member is now in exactly one of five states, held in lifecycle_state:
--   created                        recorded, no active door grant
--   pending_permission_assignment  has a door, no successful scan since
--   active                         has scanned successfully
--   inactive                       a hard expiry or the inactivity limit passed
--   archived                       inactive past the archive threshold, or
--                                  archived by an account
-- It replaces status and provisioning_status, which keep the value they held
-- when this migration ran and can no longer be written.
--
-- Columns are added rather than the table rebuilt: member_access is
-- referenced by door_authorizations (ON DELETE CASCADE), admin_users and
-- access_events, and dropping it inside a migration's transaction would
-- cascade (the trap 0024 fell into; see 0027). No row is removed.
PRAGMA foreign_keys = ON;

ALTER TABLE member_access ADD COLUMN lifecycle_state TEXT NOT NULL DEFAULT 'created'
  CHECK (lifecycle_state IN
    ('created', 'pending_permission_assignment', 'active', 'inactive', 'archived'));
ALTER TABLE member_access ADD COLUMN inactive_reason TEXT
  CHECK (inactive_reason IS NULL OR inactive_reason IN ('hard_expiry', 'inactivity'));
ALTER TABLE member_access ADD COLUMN state_changed_at_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE member_access ADD COLUMN sponsored_by_uuid TEXT;
ALTER TABLE member_access ADD COLUMN enrolled_at_module_id TEXT;

-- Why a grant was revoked, so restoring an archived member can give back
-- exactly the doors archiving took. Grants revoked before this migration have
-- no reason and are never restored.
ALTER TABLE door_authorizations ADD COLUMN revoked_reason TEXT
  CHECK (revoked_reason IS NULL OR revoked_reason IN ('account', 'member_archived', 'door_retired'));

-- ── Map every existing member ──────────────────────────────────────────────
-- "Has a door" means an unrevoked grant that has not expired: the same grant
-- the access decision would honour.

UPDATE member_access
   SET lifecycle_state = 'archived',
       state_changed_at_ms = COALESCE(archived_at_ms, created_at_ms)
 WHERE status = 'archived';

-- Why an expired member expired was never recorded: a hard expiry date in the
-- past says hard_expiry, anything else was inactivity. The archive countdown
-- starts now rather than at an unknown past moment.
UPDATE member_access
   SET lifecycle_state = 'inactive',
       inactive_reason = CASE
         WHEN expires_at_ms IS NOT NULL
          AND expires_at_ms <= CAST(strftime('%s','now') AS INTEGER) * 1000
         THEN 'hard_expiry' ELSE 'inactivity' END,
       state_changed_at_ms = CAST(strftime('%s','now') AS INTEGER) * 1000
 WHERE status = 'expired';

-- Approved members (active or suspended) by whether they hold a door and have
-- ever scanned. The inactivity clock keeps the starting point it had.
UPDATE member_access
   SET lifecycle_state = CASE
         WHEN NOT EXISTS (
           SELECT 1 FROM door_authorizations a
            WHERE a.member_uuid = member_access.uuid
              AND a.revoked_at_ms IS NULL
              AND (a.expires_at_ms IS NULL
                   OR a.expires_at_ms > CAST(strftime('%s','now') AS INTEGER) * 1000))
         THEN 'created'
         WHEN last_access_at_ms IS NULL THEN 'pending_permission_assignment'
         ELSE 'active' END,
       state_changed_at_ms = COALESCE(activated_at_ms, created_at_ms)
 WHERE status IN ('active', 'suspended') AND provisioning_status = 'active';

-- Unapproved captures, and enrollments never completed, hold no door.
UPDATE member_access
   SET lifecycle_state = 'created',
       state_changed_at_ms = created_at_ms
 WHERE status IN ('active', 'suspended') AND provisioning_status <> 'active';

-- Nothing ever set 'suspended'; any such row stays blocked as disabled.
UPDATE member_access SET enabled = 0 WHERE status = 'suspended';

-- ── Retire the old columns ─────────────────────────────────────────────────

CREATE TRIGGER IF NOT EXISTS trg_member_access_old_status_update
BEFORE UPDATE OF status, provisioning_status ON member_access
WHEN NEW.status IS NOT OLD.status OR NEW.provisioning_status IS NOT OLD.provisioning_status
BEGIN
  SELECT RAISE(ABORT, 'member_access.status and provisioning_status are retired; write lifecycle_state');
END;

CREATE TRIGGER IF NOT EXISTS trg_member_access_old_status_insert
BEFORE INSERT ON member_access
WHEN NEW.status <> 'active' OR NEW.provisioning_status <> 'active'
BEGIN
  SELECT RAISE(ABORT, 'member_access.status and provisioning_status are retired; write lifecycle_state');
END;

-- The partial indexes on the old columns no longer match any query.
DROP INDEX IF EXISTS idx_member_access_credential_active;
DROP INDEX IF EXISTS idx_member_access_expires;
DROP INDEX IF EXISTS idx_member_access_last_access;
DROP INDEX IF EXISTS idx_member_access_pending;

-- The expiry worker's sweeps and the state filters on the members list.
CREATE INDEX IF NOT EXISTS idx_member_access_state
  ON member_access(lifecycle_state, state_changed_at_ms);
CREATE INDEX IF NOT EXISTS idx_member_access_state_expires
  ON member_access(expires_at_ms)
  WHERE lifecycle_state IN ('active', 'pending_permission_assignment')
    AND expires_at_ms IS NOT NULL;
