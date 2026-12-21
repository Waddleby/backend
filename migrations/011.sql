SET LOCAL search_path = assistant, public;

-- The note is an ordinary assistant message. Only its provenance lives here.
CREATE TABLE chat_topic_notes (
    note_id uuid PRIMARY KEY REFERENCES chat_entries(message_id),
    source_id uuid NOT NULL,
    topic_id uuid NOT NULL,
    FOREIGN KEY (source_id,topic_id) REFERENCES chat_topic_links(message_id,topic_id),
    UNIQUE (source_id,topic_id)
);
CREATE INDEX chat_topic_notes_by_topic ON chat_topic_notes(topic_id);
GRANT SELECT,INSERT ON chat_topic_notes TO assistant_chat;
