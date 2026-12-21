SET LOCAL search_path=assistant,public;

-- Tracking starts only for new topic documents. Existing work stays fixed
-- until the owner elects to maintain it.
ALTER TABLE chat_documents
 ADD COLUMN following boolean NOT NULL DEFAULT false,
 ADD COLUMN checked_at timestamptz,
 ADD COLUMN source_kind text NOT NULL DEFAULT 'topic',
 ADD COLUMN source_id uuid REFERENCES messages;
ALTER TABLE document_history
 ADD COLUMN source_kind text NOT NULL DEFAULT 'topic',
 ADD COLUMN source_id uuid REFERENCES messages,
 ADD COLUMN outdated boolean NOT NULL DEFAULT false;
GRANT UPDATE(following,checked_at,source_kind,source_id) ON chat_documents TO assistant_chat;

-- A public replacement keeps the prior identity only while that exact
-- version is still following the research.
CREATE TABLE research_editions (
 schedule_id uuid PRIMARY KEY REFERENCES chat_schedules,
 document_id uuid NOT NULL REFERENCES chat_documents,
 revision bigint NOT NULL,
 task_id uuid REFERENCES chat_tasks
);
CREATE INDEX research_editions_task ON research_editions(task_id) WHERE task_id IS NOT NULL;
INSERT INTO research_editions
 SELECT r.schedule_id,d.id,d.rev,p.task_id FROM chat_schedule_runs r
 JOIN chat_schedules s ON s.id=r.schedule_id AND s.kind='research'
 JOIN chat_documents d ON d.message_id=r.message_id AND d.topic_id=s.topic_id
 LEFT JOIN task_plans p ON p.schedule_id=s.id WHERE r.outcome='delivered'
 ON CONFLICT DO NOTHING;
UPDATE chat_documents SET source_kind='research',source_id=message_id WHERE id IN(SELECT document_id FROM research_editions);
GRANT SELECT,INSERT,UPDATE(document_id,revision) ON research_editions TO assistant_chat;

-- A document's latest reason for review subsumes older pending changes.
-- References only. Text is read in the topic at dispatch and checked again
-- before publication.
ALTER TABLE chat_schedules ADD COLUMN document_update boolean NOT NULL DEFAULT false;
CREATE TABLE document_updates(
 document_id uuid PRIMARY KEY REFERENCES chat_documents,
 revision bigint NOT NULL,
 source_id uuid NOT NULL REFERENCES messages,
 reason text NOT NULL CHECK(reason IN ('decision','research','request','note','result','monitor')),
 queued_at timestamptz NOT NULL DEFAULT now(),
 schedule_id uuid REFERENCES chat_schedules
);
CREATE INDEX document_pending ON document_updates(queued_at) WHERE schedule_id IS NULL;
CREATE INDEX document_batch ON document_updates(schedule_id);
GRANT SELECT, INSERT, UPDATE, DELETE ON document_updates TO assistant_chat;
