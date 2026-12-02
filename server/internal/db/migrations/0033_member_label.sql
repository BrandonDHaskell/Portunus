-- 0033: optional human label on members.
--
-- Members are identified only by UUID, which makes the member list and the
-- access log hard to read. The label is free text the operator fills as they
-- see fit (a name, a badge number). It is personal data and members are
-- never deleted, so archiving offers to clear it. NULL means no label; the
-- CHECK mirrors the service's validation as a last line of defense.
PRAGMA foreign_keys = ON;

ALTER TABLE member_access ADD COLUMN label TEXT
  CHECK (label IS NULL OR (length(label) BETWEEN 1 AND 100));
