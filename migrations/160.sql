SET LOCAL search_path=assistant,public;

-- The call a spoken request came from. Clients keep the plain exchange with
-- the call. Its record is stored only after hanging up, so no foreign key.
ALTER TABLE chat_entries ADD COLUMN voice_call uuid CHECK(voice_call IS NULL OR voice_request);
CREATE INDEX chat_spoken ON chat_entries(voice_call) WHERE voice_call IS NOT NULL;
GRANT UPDATE(voice_call) ON chat_entries TO assistant_chat;
