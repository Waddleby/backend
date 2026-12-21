SET LOCAL search_path=assistant,public;

-- An agent may bind an open decision to a comparison, even when its
-- shortlist is still being researched. Stale links cannot complete tasks.
ALTER TABLE chat_tasks ADD COLUMN decision_id uuid, ADD COLUMN decision_rev bigint,
 ADD CHECK ((decision_id IS NULL) = (decision_rev IS NULL));
CREATE UNIQUE INDEX task_decision ON chat_tasks(decision_id) WHERE decision_id IS NOT NULL;
GRANT UPDATE(decision_id,decision_rev) ON chat_tasks TO assistant_chat;

-- Keep the existing timeline and schedule tables. Other kinds of dated
-- obligation need a label, not a schema migration for every new workflow.
ALTER TABLE record_followups DROP CONSTRAINT record_followups_kind_check,
 ADD CHECK (char_length(kind) BETWEEN 1 AND 48);
