SET LOCAL search_path = assistant, public;

-- A definite provider refusal may be re-admitted once per owner request.
-- Keep this fact across a worker restart, separately from usage retention.
-- Keep a small status update on the existing sync clock. Devices that have
-- already seen the message body can learn of a retry in another topic.
ALTER TABLE chat_entries ADD COLUMN retried boolean NOT NULL DEFAULT false,
    ADD COLUMN reply_seq bigint;
CREATE INDEX changed_replies ON chat_entries(reply_seq) WHERE reply_seq IS NOT NULL;
GRANT UPDATE(retried,reply_seq) ON chat_entries TO assistant_chat;
