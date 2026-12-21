SET LOCAL search_path=assistant,public;

-- A public research brief has no access to subsequent owner messages.
-- Keep its lease separate, while still serializing all conversation turns.
ALTER TABLE chat_entries ADD COLUMN independent_research boolean NOT NULL DEFAULT false;
DROP INDEX chat_running_by_conversation;
CREATE UNIQUE INDEX chat_running_by_conversation ON chat_entries(conversation,independent_research)
 WHERE state='running';
