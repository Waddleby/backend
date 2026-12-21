SET LOCAL search_path=assistant,public;

-- A check-in for an undated promise is not an owner-supplied deadline.
ALTER TABLE chat_commitments ADD COLUMN check_only boolean NOT NULL DEFAULT false;
-- Delay recognition with its notice. Discarded notices leave no commitments.
ALTER TABLE brief_items ADD COLUMN promises jsonb;
-- Live work uses the ordinary durable, scoped owner turn and retry path.
ALTER TABLE chat_entries ADD COLUMN voice_request boolean NOT NULL DEFAULT false;

GRANT UPDATE(voice_request) ON chat_entries TO assistant_chat;
GRANT SELECT(promises),UPDATE(promises) ON brief_items TO assistant_chat;
