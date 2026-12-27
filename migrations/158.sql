SET LOCAL search_path=assistant,public;

-- A run that ends is not the same as a task that is done. Keep what done
-- means, what a run claimed, what it learned, and when Pip looks again.
ALTER TABLE chat_tasks
 ADD COLUMN done_when text NOT NULL DEFAULT '' CHECK(char_length(done_when)<=240),
 ADD COLUMN checkpoint text NOT NULL DEFAULT '' CHECK(char_length(checkpoint)<=1024),
 ADD COLUMN outcome text NOT NULL DEFAULT '' CHECK(outcome IN ('','confirmed','unconfirmed','blocked')),
 ADD COLUMN turns_left smallint NOT NULL DEFAULT 6 CHECK(turns_left BETWEEN 0 AND 6),
 ADD COLUMN wake_at timestamptz,
 ADD COLUMN accepted_at timestamptz;
GRANT UPDATE(done_when,checkpoint,outcome,turns_left,wake_at,accepted_at) ON chat_tasks TO assistant_chat;
CREATE INDEX chat_tasks_wake ON chat_tasks(wake_at) WHERE state='waiting' AND wake_at IS NOT NULL;
-- Results from before this change were already shown as completed.
UPDATE chat_tasks SET accepted_at=updated_at WHERE state='done';

-- Short owner-visible lines. No prompt, tool argument or worker report.
CREATE TABLE task_log(
 task_id uuid NOT NULL REFERENCES chat_tasks ON DELETE CASCADE,
 n integer NOT NULL CHECK(n>0),
 at timestamptz NOT NULL DEFAULT clock_timestamp(),
 kind text NOT NULL CHECK(kind IN ('started','progress','waiting','woke','asked','answered','result','blocked','failed','done','stopped','reopened')),
 line text NOT NULL CHECK(char_length(line) BETWEEN 1 AND 240),
 message_id uuid REFERENCES messages,
 PRIMARY KEY(task_id,n)
);
GRANT SELECT,INSERT ON task_log TO assistant_chat;

-- A stopped routine stays listed for a while, so the owner can start it again.
ALTER TABLE chat_schedules ADD COLUMN stopped_at timestamptz;
GRANT UPDATE(stopped_at) ON chat_schedules TO assistant_chat;
