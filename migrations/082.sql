SET LOCAL search_path=assistant,public;

-- A topic link may point to a specific message. A repeated note can
-- legitimately have more than one source confirmation.
ALTER TABLE chat_topic_links ADD COLUMN destination_id uuid REFERENCES chat_entries(message_id);
CREATE INDEX chat_destination ON chat_topic_links(destination_id) WHERE destination_id IS NOT NULL;
UPDATE chat_topic_links l SET destination_id=n.note_id
 FROM chat_topic_notes n WHERE n.source_id=l.message_id AND n.topic_id=l.topic_id;
GRANT UPDATE(destination_id) ON chat_topic_links TO assistant_chat;
