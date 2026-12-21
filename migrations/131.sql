SET LOCAL search_path=assistant,public;

-- A confirmed refusal releases the slot while the same conversation waits.
ALTER TABLE chat_entries ADD COLUMN admit_after timestamptz,
 ADD COLUMN busy_delay integer NOT NULL DEFAULT 0 CHECK (busy_delay BETWEEN 0 AND 30);
GRANT UPDATE(admit_after,busy_delay) ON chat_entries TO assistant_chat;
