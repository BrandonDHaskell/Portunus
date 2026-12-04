-- 0002: archived is the only hold on a credential (audit Q4).
--
-- A credential's separate enabled switch goes away. A credential that was
-- disabled and not yet archived is archived now, exactly as ArchiveCredential
-- does it: its active grants are revoked with reason credential_archived at
-- the same instant as archived_at_ms, so a restore gives them back, and each
-- one gets a system credential.archive audit entry saying why.
PRAGMA foreign_keys = ON;

CREATE TEMP TABLE m0002_now AS
  SELECT CAST(strftime('%s','now') AS INTEGER) * 1000 AS ms;

CREATE TEMP TABLE m0002_held AS
  SELECT credential_id FROM credentials
   WHERE enabled = 0 AND lifecycle_state <> 'archived';

UPDATE door_grants
   SET revoked_at_ms   = (SELECT ms FROM m0002_now),
       revoked_by_uuid = NULL,
       revoked_reason  = 'credential_archived'
 WHERE revoked_at_ms IS NULL
   AND credential_id IN (SELECT credential_id FROM m0002_held);

INSERT INTO audit_log (id, occurred_at_ms, actor_type, action, resource_type, resource_id, details, result)
SELECT lower(hex(randomblob(4))) || '-' || lower(hex(randomblob(2))) || '-4' ||
       substr(lower(hex(randomblob(2))), 2) || '-' ||
       substr('89ab', (abs(random()) % 4) + 1, 1) || substr(lower(hex(randomblob(2))), 2) || '-' ||
       lower(hex(randomblob(6))),
       (SELECT ms FROM m0002_now), 'system', 'credential.archive', 'credential', credential_id,
       json_object('reason', 'disabled_becomes_archived', 'migration', 2), 'success'
  FROM m0002_held;

UPDATE credentials
   SET lifecycle_state     = 'archived',
       inactive_reason     = NULL,
       state_changed_at_ms = (SELECT ms FROM m0002_now),
       archived_at_ms      = (SELECT ms FROM m0002_now),
       archived_by_uuid    = NULL
 WHERE credential_id IN (SELECT credential_id FROM m0002_held);

DROP TABLE m0002_held;
DROP TABLE m0002_now;

ALTER TABLE credentials DROP COLUMN enabled;
