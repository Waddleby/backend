SET LOCAL search_path=assistant,public;

-- Research has no time limit. The worker renews its lease while it runs, so a
-- run without a recent renewal has lost its worker.
ALTER TABLE chat_entries ADD COLUMN renewed_at timestamptz;
GRANT UPDATE(renewed_at) ON chat_entries TO assistant_chat;

-- Larger questions get several researchers and a source check. The owner can
-- go back to a single researcher.
ALTER TABLE attention_settings ADD COLUMN research_team boolean NOT NULL DEFAULT true;
