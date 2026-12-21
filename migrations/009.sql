SET LOCAL search_path = assistant, public;

-- A confirmation may link several schedules, including ones in a new topic.
-- Deliveries already have an exact message_id on chat_schedule_runs.
CREATE TABLE chat_schedule_links (
    message_id uuid NOT NULL REFERENCES chat_entries(message_id),
    schedule_id uuid NOT NULL REFERENCES chat_schedules,
    position smallint NOT NULL CHECK (position >= 0),
    PRIMARY KEY (message_id, schedule_id)
);
GRANT SELECT, INSERT ON chat_schedule_links TO assistant_chat;
