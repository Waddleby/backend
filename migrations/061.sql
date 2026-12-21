SET LOCAL search_path=assistant,public;

-- Retain only the most recent reversible operation per topic. No chat
-- message, external action, approval, file or credential is in this journal.
CREATE TABLE project_choices (
 topic_id uuid PRIMARY KEY REFERENCES topics,
 id uuid UNIQUE NOT NULL,
 subject uuid NOT NULL,
 label text NOT NULL,
 plan_rev bigint NOT NULL,
 changes jsonb NOT NULL,
 decided_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
GRANT SELECT,INSERT,UPDATE,DELETE ON project_choices TO assistant_chat;

-- Keep the generated decision separate from a document's editable body.
-- History retains the exact note visible in that edition.
ALTER TABLE chat_documents ADD COLUMN decision text NOT NULL DEFAULT '';
ALTER TABLE document_history ADD COLUMN decision text NOT NULL DEFAULT '';
GRANT UPDATE(decision) ON chat_documents TO assistant_chat;
