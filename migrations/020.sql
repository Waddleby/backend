SET LOCAL search_path = assistant, public;

-- The launching message points back to a delegated task through feedback
-- continuations. A missing receipt remains unknown after owner review.
ALTER TABLE chat_tasks ADD COLUMN origin_message uuid REFERENCES messages;
GRANT UPDATE(origin_message) ON chat_tasks TO assistant_chat;
ALTER TABLE connector_writes ADD COLUMN checked_at timestamptz;
GRANT UPDATE(checked_at) ON connector_writes TO assistant_chat;

-- A transport batch can contain independent decisions. Only one row pays
-- for the classification. Pre-upgrade events remain standalone.
ALTER TABLE connector_events
    ADD COLUMN batch_id uuid NOT NULL DEFAULT gen_random_uuid(),
    ADD COLUMN counted boolean NOT NULL DEFAULT true,
    ADD COLUMN resource_id text NOT NULL DEFAULT '',
    ADD COLUMN resource_version text NOT NULL DEFAULT '',
    ADD COLUMN observed_at timestamptz,
    ADD COLUMN notice_at timestamptz,
    ADD COLUMN reason text NOT NULL DEFAULT '',
    ADD COLUMN message_id uuid REFERENCES messages;
CREATE UNIQUE INDEX connector_revision ON connector_events(connector,account,resource_id,resource_version) WHERE resource_id<>'';
CREATE INDEX connector_batch ON connector_events(batch_id) WHERE state='queued';
CREATE INDEX connector_subject ON connector_events(connector,account,resource_id,observed_at DESC) WHERE resource_id<>'';
CREATE INDEX connector_notice ON connector_events(notice_at) WHERE notice_at IS NOT NULL;
CREATE INDEX connector_message ON connector_events(message_id) WHERE message_id IS NOT NULL;

-- Only an explicitly bounded, discretionary check may reschedule itself.
ALTER TABLE chat_schedules ADD COLUMN stop_when text NOT NULL DEFAULT '',
    ADD COLUMN expires_at timestamptz, ADD COLUMN checks_left integer NOT NULL DEFAULT 0 CHECK(checks_left BETWEEN 0 AND 3);
GRANT UPDATE(checks_left,expires_at,stop_when) ON chat_schedules TO assistant_chat;

ALTER TABLE connector_events ADD COLUMN historical boolean NOT NULL DEFAULT false;
ALTER TABLE chat_schedule_runs ADD COLUMN notice_at timestamptz;
GRANT UPDATE(notice_at) ON chat_schedule_runs TO assistant_chat;

-- Account changes always invalidate old alerts. A current-state claim
-- requires a recent snapshot. A past occurrence may remain newsworthy.
CREATE VIEW wake_status AS
SELECT e.id,e.message_id,CASE
 WHEN a.account<>e.account OR t.state<>'active' THEN 'inactive'
 WHEN e.resource_id='' OR e.historical THEN ''
 WHEN a.seen_at<now()-interval '90 seconds' THEN 'unverified'
 WHEN a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'version',e.resource_version)) THEN ''
 WHEN NOT (a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id))) THEN 'unverified'
 ELSE 'superseded' END AS reason
FROM connector_events e JOIN connector_accounts a ON a.id=e.connector LEFT JOIN topics t ON t.id=e.topic_id;
GRANT SELECT ON wake_status TO assistant_chat;

-- Track the actual members of a digest until its last device sends.
CREATE TABLE brief_sources(message_id uuid REFERENCES messages, source_id uuid, kind text,
 PRIMARY KEY(message_id,source_id));
GRANT SELECT,INSERT,DELETE ON brief_sources TO assistant_chat;
