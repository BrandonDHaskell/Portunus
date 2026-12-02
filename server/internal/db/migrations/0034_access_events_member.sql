-- 0034: record which member each door decision was about, and index the
-- access log's filters.
--
-- Until now an event stored only the credential hash, so naming the person
-- meant joining on members' *current* credentials: after a card is reissued
-- its old events showed as unknown, and a card later given to someone else
-- pinned its old events on the new holder. Decide now writes member_uuid
-- whenever the credential matched a member, granted or denied.
PRAGMA foreign_keys = ON;

ALTER TABLE access_events ADD COLUMN member_uuid TEXT
  REFERENCES member_access(uuid) ON DELETE SET NULL;

-- Best-effort backfill for events recorded before this migration, through
-- members' current credentials. There is no credential history, so it cannot
-- be exact: events from a reissued card's old card stay NULL, and a card
-- reassigned to an existing member would misattribute. The created_at guard
-- rules out the common case, a card handed to a member enrolled after the
-- event.
UPDATE access_events
   SET member_uuid = (
         SELECT m.uuid FROM member_access m
          WHERE m.credential_hash = access_events.credential_hash
            AND m.created_at_ms <= access_events.received_at_ms)
 WHERE member_uuid IS NULL
   AND credential_hash IS NOT NULL;

-- The access log pages newest first by access_event_id, the rowid, which
-- every SQLite index carries as its last column. A single-column index on
-- the filter therefore returns its rows already in page order, with no sort.
CREATE INDEX IF NOT EXISTS idx_access_events_door   ON access_events(door_id);
CREATE INDEX IF NOT EXISTS idx_access_events_member ON access_events(member_uuid);
CREATE INDEX IF NOT EXISTS idx_access_events_module ON access_events(module_id);
