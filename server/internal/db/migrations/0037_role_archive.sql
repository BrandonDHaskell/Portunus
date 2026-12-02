-- 0037: roles are archived, never deleted.
--
-- Portunus keeps every record. A role that is no longer wanted is archived:
-- it stays in the table with its permissions, no account may hold it, and it
-- can be restored later. Each archive and restore is stamped on the row (who
-- and when) as well as in the audit log.
--
-- The role.delete permission becomes role.archive (covering archive and
-- restore). It is renamed in place, so every role that could delete a role
-- can now archive one and no role_permissions row is removed.
PRAGMA foreign_keys = ON;

ALTER TABLE roles ADD COLUMN archived_at_ms   INTEGER;
ALTER TABLE roles ADD COLUMN archived_by_uuid TEXT;
ALTER TABLE roles ADD COLUMN restored_at_ms   INTEGER;
ALTER TABLE roles ADD COLUMN restored_by_uuid TEXT;

UPDATE OR IGNORE role_permissions SET permission = 'role.archive' WHERE permission = 'role.delete';

CREATE TRIGGER IF NOT EXISTS trg_roles_no_delete
BEFORE DELETE ON roles
BEGIN
  SELECT RAISE(ABORT, 'roles are permanent: archive instead of delete');
END;

CREATE TRIGGER IF NOT EXISTS trg_roles_archive_guard
BEFORE UPDATE OF archived_at_ms ON roles
WHEN NEW.archived_at_ms IS NOT NULL AND OLD.archived_at_ms IS NULL
 AND (OLD.is_system = 1 OR EXISTS (SELECT 1 FROM admin_users WHERE role_id = OLD.role_id))
BEGIN
  SELECT RAISE(ABORT, 'a system role, or a role an account holds, cannot be archived');
END;

CREATE TRIGGER IF NOT EXISTS trg_admin_users_role_not_archived_insert
BEFORE INSERT ON admin_users
WHEN EXISTS (SELECT 1 FROM roles WHERE role_id = NEW.role_id AND archived_at_ms IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'an archived role cannot be assigned');
END;

CREATE TRIGGER IF NOT EXISTS trg_admin_users_role_not_archived_update
BEFORE UPDATE OF role_id ON admin_users
WHEN NEW.role_id IS NOT OLD.role_id
 AND EXISTS (SELECT 1 FROM roles WHERE role_id = NEW.role_id AND archived_at_ms IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'an archived role cannot be assigned');
END;
