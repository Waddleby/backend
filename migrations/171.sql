SET LOCAL search_path=assistant,public;

-- What Pip and the owner say to each other about one job. It stays with the job,
-- so the conversation only gets the start and the result.
CREATE TABLE browser_messages(
 n bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 run_id uuid NOT NULL REFERENCES browser_runs ON DELETE CASCADE,
 author text NOT NULL CHECK(author IN ('pip','you')),
 body text NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 8192),
 at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX browser_thread ON browser_messages(run_id,n);
GRANT SELECT,INSERT ON browser_messages TO assistant_chat;

-- A question belongs to its job now and no longer to a message.
UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE state='pending' AND proposal->>'source'='browser';
ALTER TABLE browser_runs DROP COLUMN question_id, ADD COLUMN question jsonb;
UPDATE browser_runs SET question=jsonb_build_object('id',gen_random_uuid(),'text',step,'choices','[]'::jsonb) WHERE waits_for='answer';
ALTER TABLE browser_runs ADD CHECK((question IS NOT NULL)=(waits_for='answer'));

-- Each job has a window and a sign-in state of its own, so several can run.
DROP INDEX browser_running;
CREATE INDEX browser_running ON browser_runs(claimed_at) WHERE state='running';
