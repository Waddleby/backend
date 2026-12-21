-- Applied and recorded in the migration runner's transaction.
SET LOCAL search_path = assistant, public;
CREATE ROLE assistant_chat NOLOGIN;
CREATE TABLE chat_entries (
    message_id uuid PRIMARY KEY REFERENCES messages,
    seq bigint NOT NULL UNIQUE CHECK (seq > 0),
    state text CHECK (state IN ('stored','queued','running','completed','failed')),
    claimed_at timestamptz,
    CHECK ((state IS NOT DISTINCT FROM 'running') = (claimed_at IS NOT NULL))
);
CREATE INDEX message_replies ON messages(reply_to) WHERE reply_to IS NOT NULL;
CREATE INDEX chat_pending ON chat_entries(seq) WHERE state IN ('queued','running');
CREATE UNIQUE INDEX chat_one_running ON chat_entries(state) WHERE state = 'running';
GRANT USAGE ON SCHEMA assistant TO assistant_chat;
GRANT SELECT ON topics, schema_versions, messages, sync_clock, chat_entries TO assistant_chat;
GRANT INSERT ON messages, chat_entries, sync_batches TO assistant_chat;
GRANT SELECT(seq) ON sync_batches TO assistant_chat;
GRANT UPDATE(head) ON sync_clock TO assistant_chat;
GRANT UPDATE(last_activity_at,rev) ON topics TO assistant_chat;
GRANT UPDATE(rev) ON messages TO assistant_chat;
GRANT UPDATE(state,claimed_at) ON chat_entries TO assistant_chat;
