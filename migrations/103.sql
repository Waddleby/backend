SET LOCAL search_path=assistant,public;

-- Historical counts belong to the response that made the change. No note
-- text, source IDs or permissions are copied into the conversation.
ALTER TABLE chat_entries
 ADD COLUMN memories_saved smallint NOT NULL DEFAULT 0 CHECK (memories_saved>=0),
 ADD COLUMN memories_suggested smallint NOT NULL DEFAULT 0 CHECK (memories_suggested>=0);
GRANT UPDATE(memories_saved,memories_suggested) ON chat_entries TO assistant_chat;
