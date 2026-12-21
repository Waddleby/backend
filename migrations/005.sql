SET LOCAL search_path = assistant, public;

-- Keep navigation independent of generated text and the recent request window.
CREATE TABLE chat_topic_links (
    message_id uuid NOT NULL REFERENCES chat_entries(message_id),
    topic_id uuid NOT NULL REFERENCES topics(id),
    PRIMARY KEY(message_id, topic_id)
);
GRANT SELECT, INSERT ON chat_topic_links TO assistant_chat;
