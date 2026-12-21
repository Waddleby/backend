SET LOCAL search_path=assistant,public;

-- A condensed reading is derived from one immutable revision. Deleting or
-- replacing that revision also removes its alternate wording.
ALTER TABLE memory_records ADD COLUMN concise_key text;
ALTER TABLE chat_memory ADD COLUMN dreamed_at timestamptz;
GRANT UPDATE(dreamed_at) ON chat_memory TO assistant_chat;
ALTER TABLE chat_entries ADD COLUMN setup_attention bigint;
CREATE OR REPLACE VIEW content_files(key) AS
 SELECT identity_key FROM chat_automation
 UNION ALL SELECT content_key FROM memory_records
 UNION ALL SELECT content_key FROM personal_skills
 UNION ALL SELECT content_key FROM chat_documents
 UNION ALL SELECT content_key FROM document_history
 UNION ALL SELECT 'attachments/'||digest||'.bin' FROM chat_files
 UNION ALL SELECT preview_key FROM chat_files WHERE preview_key IS NOT NULL
 UNION ALL SELECT excerpt_key FROM chat_files
 UNION ALL SELECT concise_key FROM memory_records WHERE concise_key IS NOT NULL;

CREATE OR REPLACE FUNCTION attention_allowed(area text, local_at timestamp, important boolean) RETURNS boolean LANGUAGE sql STABLE AS $$
 SELECT CASE cfg.areas->area->>'mode'
 WHEN 'work' THEN work_end(cfg,local_at) IS NOT NULL
 WHEN 'work_briefs' THEN important OR work_end(cfg,local_at) IS NOT NULL
 WHEN 'personal' THEN important OR work_end(cfg,local_at) IS NULL
 ELSE true END
 FROM attention_settings cfg
$$;
