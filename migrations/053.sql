SET LOCAL search_path=assistant,public;

-- A monitor uses the ordinary conversation lease, attempt log and scheduled
-- budget. Unlike a recurring reminder, its next due time depends on evidence.
ALTER TABLE chat_schedules DROP CONSTRAINT chat_schedules_kind_check,
 ADD CONSTRAINT chat_schedules_kind_check CHECK(kind IN ('reminder','research','followup','recurring','monitor'));
CREATE TABLE topic_monitors(
 schedule_id uuid PRIMARY KEY REFERENCES chat_schedules,
 topic_id uuid NOT NULL REFERENCES topics,
 task_id uuid REFERENCES chat_tasks,
 title text NOT NULL CHECK(char_length(title) BETWEEN 1 AND 100),
 comparison text NOT NULL CHECK(comparison IN ('below','at_most','above','at_least','available','changed')),
 threshold text NOT NULL DEFAULT '',
 unit text NOT NULL DEFAULT '',
 repeat_matches boolean NOT NULL DEFAULT false,
 ends_at timestamptz NOT NULL,
 status text NOT NULL DEFAULT 'active' CHECK(status IN ('active','paused','met','stopped','expired','resolved')),
 last_value text NOT NULL DEFAULT '',
 matched boolean NOT NULL DEFAULT false,
 level integer NOT NULL DEFAULT 0 CHECK(level BETWEEN 0 AND 8),
 last_checked timestamptz,
 reason text NOT NULL DEFAULT '',
 started_at timestamptz NOT NULL DEFAULT now(),
 definition bigint NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX monitor_title ON topic_monitors(topic_id,lower(title)) WHERE status IN ('active','paused');
CREATE INDEX monitor_expiry ON topic_monitors(ends_at) WHERE status IN ('active','paused');
CREATE TABLE monitor_readings(
 run_id uuid PRIMARY KEY REFERENCES chat_schedule_runs,
 schedule_id uuid NOT NULL REFERENCES topic_monitors,
 observed_at timestamptz NOT NULL,
 value text NOT NULL,
 summary text NOT NULL,
 source text NOT NULL,
 matched boolean NOT NULL,
 reason text NOT NULL,
 definition bigint NOT NULL
);
CREATE INDEX monitor_recency ON monitor_readings(schedule_id,observed_at DESC);
GRANT SELECT,INSERT,UPDATE ON topic_monitors TO assistant_chat;
GRANT SELECT,INSERT ON monitor_readings TO assistant_chat;
CREATE VIEW current_monitors AS
 SELECT m.*,s.rev,s.detail,s.due_at,
 EXISTS(SELECT FROM chat_schedule_runs r WHERE r.schedule_id=m.schedule_id AND r.outcome='running') AS running
 FROM topic_monitors m JOIN chat_schedules s ON s.id=m.schedule_id AND m.topic_id=s.topic_id;
GRANT SELECT ON current_monitors TO assistant_chat;
