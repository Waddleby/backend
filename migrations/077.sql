SET LOCAL search_path=assistant,public;
ALTER TABLE chat_automation ADD COLUMN hidden_tips text[] NOT NULL DEFAULT '{}';
GRANT UPDATE(hidden_tips) ON chat_automation TO assistant_chat;
