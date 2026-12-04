-- 0004: only a door in service gets a grant or a module (audit DB-INT-04).
--
-- The services check that a door is not retired before granting it or
-- commissioning a module onto it, and the stores check again inside the
-- write. These triggers refuse it for any writer, so a door retired a
-- moment earlier, or a write that skips the services, cannot add access to
-- a retired door.
PRAGMA foreign_keys = ON;

CREATE TRIGGER IF NOT EXISTS trg_door_grants_door_in_service
BEFORE INSERT ON door_grants
WHEN NEW.revoked_at_ms IS NULL
 AND EXISTS (SELECT 1 FROM doors WHERE door_id = NEW.door_id AND retired_at_ms IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'a retired door cannot be granted');
END;

CREATE TRIGGER IF NOT EXISTS trg_modules_door_in_service
BEFORE UPDATE OF door_id ON modules
WHEN NEW.door_id IS NOT NULL
 AND NEW.door_id IS NOT OLD.door_id
 AND EXISTS (SELECT 1 FROM doors WHERE door_id = NEW.door_id AND retired_at_ms IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'a module cannot be put on a retired door');
END;
