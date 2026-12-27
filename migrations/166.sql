SET LOCAL search_path=assistant,public;

-- Personal apps are gone. A saved app stays as an ordinary document that shows
-- its source. It must not be offered for updates, because it was never a report.
UPDATE chat_documents SET following=false,outdated=false WHERE is_program;

-- Without a reference here, the collector deletes the inputs and results.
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
 UNION ALL SELECT picture_key FROM call_pictures WHERE picture_key IS NOT NULL;

-- The view keeps its columns and grants. Documents are no longer told apart.
DO $$
BEGIN
    EXECUTE 'CREATE OR REPLACE VIEW knowledge_edges AS '||
        replace(pg_get_viewdef('knowledge_edges'::regclass),' AND (NOT d.is_program)','');
END $$;

-- This fails, and undoes the migration, if anything still reads the columns.
DROP TABLE program_runs;
ALTER TABLE chat_documents DROP COLUMN is_program,DROP COLUMN pinned_app,DROP COLUMN app_alerts;
