SET LOCAL search_path = assistant, public;
ALTER TABLE chat_automation ADD COLUMN last_brief date;
GRANT UPDATE(last_brief) ON chat_automation TO assistant_chat;
