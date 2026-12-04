-- 0006: an audit entry's details are a JSON object (DB-REC-03), and giving
-- another account a temporary password is its own permission (audit Q13).
--
-- The details rule applies to entries written from now on. Older entries
-- that hold plain text stay as they were written: they are records, and
-- readers already handle them.
PRAGMA foreign_keys = ON;

CREATE TRIGGER IF NOT EXISTS trg_audit_log_details_json
BEFORE INSERT ON audit_log
WHEN NEW.details IS NOT NULL
 AND (NOT json_valid(NEW.details) OR json_type(NEW.details) <> 'object')
BEGIN
  SELECT RAISE(ABORT, 'audit_log.details must be a JSON object');
END;

-- Resetting a password was part of admin_user.edit, so anyone who could
-- change an account's role could take it over. Only the admin role holds the
-- new permission at first; an admin may reset another admin.
INSERT OR IGNORE INTO role_permissions (role_id, permission, granted_at_ms)
VALUES ('admin', 'admin_user.reset_password', CAST(strftime('%s','now') AS INTEGER) * 1000);
