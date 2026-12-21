SET LOCAL search_path = assistant, public;
ALTER TABLE chat_documents ADD COLUMN rev bigint NOT NULL DEFAULT 1,
 ADD COLUMN updated_at timestamptz;
CREATE TABLE document_history (
 document_id uuid NOT NULL REFERENCES chat_documents,
 rev bigint NOT NULL, title text NOT NULL, body text NOT NULL,
 message_id uuid NOT NULL REFERENCES messages, saved_at timestamptz NOT NULL,
 PRIMARY KEY(document_id,rev)
);
CREATE INDEX document_history_links ON document_history(message_id);
GRANT SELECT,INSERT ON document_history TO assistant_chat;
GRANT UPDATE(title,body,message_id,rev,updated_at) ON chat_documents TO assistant_chat;
