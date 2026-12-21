SET LOCAL search_path=assistant,public;

-- One current run per artifact. The lease and run id fence stale workers.
CREATE TABLE program_runs (
 document_id uuid PRIMARY KEY REFERENCES chat_documents ON DELETE CASCADE,
 edition bigint NOT NULL,
 id uuid NOT NULL UNIQUE,
 grant_hash text NOT NULL,
 cadence text NOT NULL CHECK(cadence IN ('once','hourly','daily')),
 action text NOT NULL,
 input_key text NOT NULL,
 result_key text,
 status text NOT NULL CHECK(status IN ('queued','running','ready','failed','cancelled')),
 reason text NOT NULL DEFAULT '',
 due_at timestamptz,
 started_at timestamptz,
 lease uuid,
 attempts integer NOT NULL DEFAULT 0,
 updated_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,UPDATE,DELETE ON program_runs TO assistant_chat;
CREATE INDEX due_programs ON program_runs(due_at) WHERE due_at IS NOT NULL;

CREATE OR REPLACE VIEW content_files(key) AS
 SELECT identity_key FROM chat_automation
 UNION ALL SELECT content_key FROM memory_records
 UNION ALL SELECT content_key FROM personal_skills
 UNION ALL SELECT content_key FROM chat_documents
 UNION ALL SELECT content_key FROM document_history
 UNION ALL SELECT 'attachments/'||digest||'.bin' FROM chat_files
 UNION ALL SELECT preview_key FROM chat_files WHERE preview_key IS NOT NULL
 UNION ALL SELECT excerpt_key FROM chat_files
 UNION ALL SELECT concise_key FROM memory_records WHERE concise_key IS NOT NULL
 UNION ALL SELECT transcript_key FROM voice_calls
 UNION ALL SELECT value FROM chat_schedule_runs r CROSS JOIN LATERAL jsonb_each_text(r.checkpoints)
 UNION ALL SELECT input_key FROM program_runs
 UNION ALL SELECT result_key FROM program_runs WHERE result_key IS NOT NULL;

