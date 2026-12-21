SET LOCAL search_path = assistant, public;

-- Metadata belongs to the logical turn. Keep the existing state, leases and
-- schedule reservations authoritative. No prompts or tool arguments here.
ALTER TABLE chat_entries
    ADD COLUMN run_started timestamptz,
    ADD COLUMN run_finished timestamptz,
    ADD COLUMN run_info jsonb;
GRANT INSERT(run_started), UPDATE(run_started,run_finished,run_info) ON chat_entries TO assistant_chat;
CREATE INDEX chat_recent_turns ON chat_entries(run_started DESC) WHERE run_started IS NOT NULL;
CREATE INDEX chat_recent_requests ON chat_requests((coalesce(resolved_at,created_at)) DESC);
