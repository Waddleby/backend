SET LOCAL search_path = assistant, public;
-- Keep supplier fixtures and future private topics outside the connected workspace.
ALTER TABLE topics
    ADD COLUMN in_workspace boolean NOT NULL DEFAULT false CHECK (NOT in_workspace OR (NOT is_chat AND NOT private)),
    ADD COLUMN codex_visible boolean NOT NULL DEFAULT false,
    ADD COLUMN last_reply_seq bigint NOT NULL DEFAULT 0,
    ADD COLUMN work_rev bigint NOT NULL DEFAULT 1;
CREATE UNIQUE INDEX workspace_name ON topics(lower(name)) WHERE in_workspace AND state='active';
GRANT INSERT(id,slug,name,in_workspace,codex_visible,creation_reason,status_line),
      UPDATE(name,status_line,pinned,state,archived_at,work_rev,codex_visible,last_reply_seq) ON topics TO assistant_chat;

CREATE TABLE chat_tasks (
    id uuid PRIMARY KEY,
    topic_id uuid NOT NULL REFERENCES topics,
    codex_visible boolean NOT NULL DEFAULT false,
    title text NOT NULL CHECK(length(title) BETWEEN 1 AND 240),
    status text NOT NULL DEFAULT '' CHECK(length(status)<=240),
    state text NOT NULL DEFAULT 'open' CHECK(state IN ('open','queued','running','waiting','done','cancelled','failed')),
    rev bigint NOT NULL DEFAULT 1,
    turn_id uuid UNIQUE REFERENCES chat_entries(message_id),
    result_id uuid REFERENCES messages,
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX chat_tasks_topic ON chat_tasks(topic_id,state);
CREATE TABLE chat_requests (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    topic_id uuid NOT NULL REFERENCES topics,
    message_id uuid NOT NULL REFERENCES messages,
    task_id uuid REFERENCES chat_tasks,
    proposal jsonb NOT NULL,
    target_rev bigint NOT NULL,
    state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','approved','declined','answered','cancelled')),
    created_at timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz,
    CHECK ((state='pending') = (resolved_at IS NULL))
);
CREATE INDEX chat_requests_pending ON chat_requests(topic_id) WHERE state='pending';
-- A hash is sufficient to recognize retries without retaining a second copy of the answer.
CREATE TABLE chat_work_receipts (id uuid PRIMARY KEY, digest bytea NOT NULL);
GRANT SELECT, INSERT ON chat_tasks, chat_requests, chat_work_receipts TO assistant_chat;
GRANT UPDATE(title,status,state,rev,turn_id,result_id,updated_at,codex_visible) ON chat_tasks TO assistant_chat;
GRANT UPDATE(state,resolved_at) ON chat_requests TO assistant_chat;
