SET LOCAL search_path = assistant, public;

-- Several overnight runs can share one Main Chat brief.
ALTER TABLE chat_schedule_runs DROP CONSTRAINT chat_schedule_runs_message_id_key,
    DROP CONSTRAINT chat_schedule_runs_outcome_check,
    ADD CHECK(outcome IN ('running','delivered','deferred','silent','failed','cancelled')),
    ADD COLUMN result_hash bytea;
CREATE INDEX schedule_delivery ON chat_schedule_runs(message_id) WHERE message_id IS NOT NULL;
GRANT UPDATE(result_hash) ON chat_schedule_runs TO assistant_chat;
ALTER TABLE connector_events DROP CONSTRAINT connector_events_state_check,
    ADD CHECK(state IN ('queued','running','delivered','deferred','silent','failed'));

CREATE TABLE brief_items (
    source_id uuid PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('schedule','event','approval')),
    topic_id uuid NOT NULL REFERENCES topics,
    body text NOT NULL,
    saved_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
ALTER TABLE brief_items ADD COLUMN release_at timestamptz;
-- Keep existing approval retries when upgrading the shared delivery queue.
ALTER TABLE approval_push RENAME TO chat_push;
ALTER TABLE chat_push DROP CONSTRAINT approval_push_pkey,
    ALTER COLUMN request_id DROP NOT NULL,
    ADD COLUMN message_id uuid REFERENCES messages ON DELETE CASCADE,
    ADD COLUMN kind text NOT NULL DEFAULT 'approval' CHECK(kind IN ('approval','brief','urgent','update')),
    ADD CHECK ((kind='approval')=(request_id IS NOT NULL) AND num_nonnulls(message_id,request_id)=1),
    ADD UNIQUE (request_id,device_id), ADD UNIQUE (message_id,device_id);
GRANT SELECT,INSERT,DELETE ON brief_items TO assistant_chat;
