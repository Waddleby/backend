SET LOCAL search_path=assistant,public;
-- A local starting point is never a task result or an authorization.
CREATE TABLE morning_starters (
 task_id uuid PRIMARY KEY REFERENCES chat_tasks ON DELETE CASCADE,
 task_rev bigint NOT NULL,
 day date NOT NULL,
 body text NOT NULL CHECK(length(body) BETWEEN 1 AND 640)
);
GRANT SELECT,INSERT,UPDATE ON morning_starters TO assistant_chat;
