SET LOCAL search_path=assistant,public;

-- A source is never a project edit by itself. Preserve the submitted reading
-- alongside the accepted values, including the source of every revision.
CREATE TABLE project_records (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics,
 source_id uuid NOT NULL REFERENCES messages,
 reply_id uuid NOT NULL REFERENCES messages,
 file_digest text,
 reading jsonb NOT NULL,
 pages integer[] NOT NULL,
 record_key text NOT NULL,
 status text NOT NULL CHECK(status IN ('review','current','superseded','dismissed','undone')),
 rev bigint NOT NULL DEFAULT 1,
 prior_id uuid REFERENCES project_records,
 resolved jsonb,
 question text NOT NULL DEFAULT '',
 effects jsonb NOT NULL DEFAULT '{}',
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 changed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK (file_digest IS NULL OR length(file_digest)=64),
 CHECK (status <> 'current' OR resolved IS NOT NULL),
 UNIQUE (source_id,record_key)
);
CREATE UNIQUE INDEX current_record ON project_records(topic_id,record_key) WHERE status='current';
CREATE INDEX project_record_history ON project_records(topic_id,changed_at DESC,id);
CREATE INDEX record_source_digest ON project_records(file_digest) WHERE file_digest IS NOT NULL;
CREATE INDEX record_reply ON project_records(reply_id);
GRANT SELECT,INSERT,UPDATE(topic_id,record_key,status,rev,prior_id,resolved,question,effects,changed_at) ON project_records TO assistant_chat;
