SET LOCAL search_path=assistant,public;
-- migrate streams the locked rows to durable files before replacing the bodies.
-- Verify every resulting reference against disk before commit.
CREATE FUNCTION pg_temp.owner_key(folder text, data bytea, ext text DEFAULT '.md')
RETURNS text LANGUAGE sql IMMUTABLE STRICT AS $$
 SELECT folder || '/' || encode(sha256(data),'hex') || ext
$$;

ALTER TABLE chat_automation ADD COLUMN identity_key text;
UPDATE chat_automation SET identity_key=pg_temp.owner_key('identity',convert_to('Name: '||assistant_name||E'\nColor: '||assistant_color||E'\n','UTF8'));
ALTER TABLE chat_automation ALTER COLUMN identity_key SET NOT NULL, DROP COLUMN assistant_name, DROP COLUMN assistant_color;
GRANT UPDATE(identity_key) ON chat_automation TO assistant_chat;

DROP INDEX memory_search;
ALTER TABLE memory_records RENAME COLUMN body TO content_key;
UPDATE memory_records SET content_key=pg_temp.owner_key('memory',convert_to(content_key,'UTF8'));
ALTER TABLE memory_records DROP CONSTRAINT memory_records_body_check;
ALTER TABLE personal_skills RENAME COLUMN body TO content_key;
UPDATE personal_skills SET content_key=pg_temp.owner_key('skills',convert_to('# '||title||E'\n\n'||content_key,'UTF8'));

-- context_sources now signs the decision and immutable file key. Resolve
-- excerpts only after its existing per-conversation visibility checks.
ALTER TABLE chat_documents RENAME COLUMN body TO content_key;
ALTER TABLE document_history RENAME COLUMN body TO content_key;
ALTER TABLE chat_documents ADD COLUMN body_bytes int, ADD COLUMN json_bytes int;
UPDATE chat_documents SET body_bytes=octet_length(content_key),json_bytes=octet_length(to_jsonb(content_key)::text),
 content_key=pg_temp.owner_key('documents',convert_to('# '||title||E'\n\n'||content_key,'UTF8'));
UPDATE document_history SET content_key=pg_temp.owner_key('documents',convert_to('# '||title||E'\n\n'||content_key,'UTF8'));
ALTER TABLE chat_documents ALTER COLUMN body_bytes SET NOT NULL, ALTER COLUMN json_bytes SET NOT NULL;
GRANT UPDATE(body_bytes,json_bytes) ON chat_documents TO assistant_chat;

ALTER TABLE chat_files ADD COLUMN original_size integer, ADD COLUMN part_hashes bytea[], ADD COLUMN preview_size integer,
 ADD COLUMN preview_key text, ADD COLUMN excerpt_key text;
UPDATE chat_files SET original_size=octet_length(original),
 part_hashes=ARRAY(SELECT sha256(substring(original FROM pos FOR 65536)) FROM generate_series(1,octet_length(original),65536) pos ORDER BY pos),
 preview_size=octet_length(preview),
 preview_key=pg_temp.owner_key('previews',preview,'.jpg'),excerpt_key=pg_temp.owner_key('excerpts',convert_to(excerpt,'UTF8'),'.txt');
ALTER TABLE chat_files ALTER COLUMN original_size SET NOT NULL, ALTER COLUMN part_hashes SET NOT NULL, ALTER COLUMN excerpt_key SET NOT NULL,
 DROP COLUMN original, DROP COLUMN preview, DROP COLUMN excerpt;

CREATE VIEW content_files(key) AS
 SELECT identity_key FROM chat_automation
 UNION ALL SELECT content_key FROM memory_records
 UNION ALL SELECT content_key FROM personal_skills
 UNION ALL SELECT content_key FROM chat_documents
 UNION ALL SELECT content_key FROM document_history
 UNION ALL SELECT 'attachments/'||digest||'.bin' FROM chat_files
 UNION ALL SELECT preview_key FROM chat_files WHERE preview_key IS NOT NULL
 UNION ALL SELECT excerpt_key FROM chat_files;
GRANT SELECT ON content_files TO assistant_chat;
