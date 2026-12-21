SET LOCAL search_path=assistant,public;

-- Domains observed in page actions, independent of the final report's citations.
ALTER TABLE chat_schedule_runs ADD COLUMN visited_sites text[] NOT NULL DEFAULT '{}'
    CHECK (cardinality(visited_sites) <= 32);
GRANT UPDATE(visited_sites) ON chat_schedule_runs TO assistant_chat;
