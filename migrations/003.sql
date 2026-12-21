-- The owner edits one bounded notebook for Main Chat. Only its current
-- contents are retained. An edit invalidates the previous prompt context.
SET LOCAL search_path = assistant, public;
CREATE TABLE chat_memory (
    chat_id uuid PRIMARY KEY REFERENCES topics,
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    context_floor bigint NOT NULL DEFAULT 0 CHECK (context_floor >= 0),
    notes jsonb NOT NULL DEFAULT '[]' CHECK (
        jsonb_typeof(notes) = 'array' AND jsonb_array_length(notes) <= 32
    )
);
INSERT INTO chat_memory(chat_id) SELECT id FROM topics WHERE is_chat;
GRANT SELECT, UPDATE(version, context_floor, notes) ON chat_memory TO assistant_chat;

-- Local acknowledgements must never be used to reconstruct forgotten notes.
ALTER TABLE chat_entries ADD COLUMN memory_command boolean NOT NULL DEFAULT false;
