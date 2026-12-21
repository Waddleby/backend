SET LOCAL search_path = assistant, public;
CREATE TABLE chat_documents (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics,
 message_id uuid NOT NULL REFERENCES messages,
 title text NOT NULL, body text NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX chat_documents_recent ON chat_documents(created_at DESC,id);
CREATE INDEX chat_documents_message ON chat_documents(message_id);
GRANT SELECT, INSERT ON chat_documents TO assistant_chat;
