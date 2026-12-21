SET LOCAL search_path = assistant, public;

-- Option IDs are local to the immutable question. Keep answer readable for
-- older clients and the continuation even when another client chose options.
ALTER TABLE chat_requests ADD COLUMN selections text[] NOT NULL DEFAULT '{}'
    CHECK (cardinality(selections) = 0 OR
           (state='answered' AND proposal->>'tool'='ask_feedback'
            AND cardinality(selections) BETWEEN 1 AND 6));
GRANT UPDATE(selections) ON chat_requests TO assistant_chat;
