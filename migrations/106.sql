SET LOCAL search_path=assistant,public;

-- Recheck a discretionary update while its conversation is busy.
GRANT UPDATE(release_at) ON brief_items TO assistant_chat;
