SET LOCAL search_path=assistant,public;

-- Display order never changes a deadline, a task revision or an approval.
-- Keep one prior move per task and replace it on the next local day.
CREATE TABLE day_order (
    task_id uuid PRIMARY KEY REFERENCES chat_tasks ON DELETE CASCADE,
    day date NOT NULL,
    task_rev bigint NOT NULL,
    revision bigint NOT NULL DEFAULT 1,
    preference text NOT NULL CHECK (preference IN ('first','later','normal')),
    prior text CHECK (prior IN ('first','later','normal')),
    position bigint NOT NULL,
    prev_position bigint NOT NULL DEFAULT 0
);
GRANT SELECT,INSERT,UPDATE ON day_order TO assistant_chat;

-- Only a turn which actually read a day's plan may reorder it.
CREATE TABLE day_reads (
    attempt text PRIMARY KEY REFERENCES inference_attempts ON DELETE CASCADE,
    digest text NOT NULL
);
GRANT SELECT,INSERT ON day_reads TO assistant_chat;
