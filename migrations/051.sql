SET LOCAL search_path=assistant,public;

-- A decision belongs to its topic. Keep one compact fact and the visible
-- message it came from, never a second copy of the Main Chat transcript.
CREATE TABLE project_changes (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics,
 message_id uuid NOT NULL REFERENCES chat_entries(message_id),
 label text NOT NULL CHECK (char_length(label) BETWEEN 1 AND 100),
 detail text NOT NULL CHECK (char_length(detail) BETWEEN 1 AND 240),
 affected uuid[] NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(topic_id,message_id)
);
CREATE INDEX latest_change ON project_changes(topic_id,lower(label),created_at DESC);
GRANT SELECT,INSERT ON project_changes TO assistant_chat;

-- A paused step cannot become eligible just because its dependencies finish.
ALTER TABLE task_plans ADD COLUMN review boolean NOT NULL DEFAULT false;
ALTER TABLE chat_schedules ADD COLUMN superseded boolean NOT NULL DEFAULT false;
ALTER TABLE chat_documents ADD COLUMN outdated boolean NOT NULL DEFAULT false;
GRANT UPDATE(superseded) ON chat_schedules TO assistant_chat;
GRANT UPDATE(outdated) ON chat_documents TO assistant_chat;

-- A previously completed web result can be invalidated while its history
-- remains readable. Never infer affected items by words in a transcript.
CREATE VIEW project_work AS
 SELECT t.id,t.topic_id,'task' AS kind,t.title,p.detail,
        CASE WHEN p.review THEN 'review' ELSE t.state END AS state,
        concat_ws('/',t.rev,p.schedule_id,s.rev,s.cancelled,r.outcome,p.basis,p.review) AS version,t.updated_at
 FROM chat_tasks t JOIN task_plans p ON p.task_id=t.id
 LEFT JOIN chat_schedules s ON s.id=p.schedule_id
 LEFT JOIN chat_schedule_runs r ON r.schedule_id=s.id
 WHERE t.codex_visible AND p.mode<>'manual'
 AND (t.state='open' AND (s.id IS NULL OR NOT s.cancelled) OR
     t.state='done' AND r.outcome='delivered' AND r.message_id=t.result_id)
 UNION ALL
 SELECT s.id,s.topic_id,'research',left(s.detail,100),s.detail,coalesce(r.outcome,'scheduled'),
        concat_ws('/',s.rev,r.outcome),coalesce(r.started_at,s.anchor)
 FROM chat_schedules s LEFT JOIN chat_schedule_runs r ON r.schedule_id=s.id
 WHERE s.kind='research' AND NOT s.cancelled AND NOT s.superseded
 AND EXISTS(SELECT FROM chat_schedule_links WHERE schedule_id=s.id)
 AND NOT EXISTS(SELECT FROM task_plans WHERE schedule_id=s.id)
 AND (s.due_at IS NOT NULL OR r.outcome IN ('running','deferred','delivered'));
GRANT SELECT ON project_work TO assistant_chat;
