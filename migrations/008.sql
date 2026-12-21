SET LOCAL search_path = assistant, public;

CREATE TABLE chat_schedules (
    id uuid PRIMARY KEY,
    topic_id uuid NOT NULL REFERENCES topics,
    kind text NOT NULL CHECK(kind IN ('reminder','followup','recurring')),
    detail text NOT NULL CHECK(length(detail) BETWEEN 1 AND 240),
    cadence text NOT NULL CHECK(cadence IN ('once','daily','weekly')),
    zone text NOT NULL,
    anchor timestamptz NOT NULL,
    due_at timestamptz,
    cancelled boolean NOT NULL DEFAULT false,
    rev bigint NOT NULL DEFAULT 1,
    CHECK ((kind='recurring') = (cadence<>'once')),
    CHECK (NOT cancelled OR due_at IS NULL)
);
CREATE INDEX chat_schedule_due ON chat_schedules(due_at) WHERE due_at IS NOT NULL;

-- One reservation per occurrence. An interrupted provider call is never retried implicitly.
CREATE TABLE chat_schedule_runs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    schedule_id uuid NOT NULL REFERENCES chat_schedules,
    scheduled_for timestamptz NOT NULL,
    started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    turn_id uuid UNIQUE REFERENCES chat_entries(message_id),
    message_id uuid UNIQUE REFERENCES messages,
    detail text NOT NULL,
    outcome text NOT NULL CHECK(outcome IN ('running','delivered','silent','failed','cancelled')),
    UNIQUE(schedule_id, scheduled_for)
);
CREATE INDEX chat_schedule_recent ON chat_schedule_runs(started_at DESC);
GRANT SELECT,INSERT ON chat_schedules,chat_schedule_runs TO assistant_chat;
GRANT UPDATE(detail,anchor,due_at,zone,cancelled,rev) ON chat_schedules TO assistant_chat;
GRANT UPDATE(outcome,message_id) ON chat_schedule_runs TO assistant_chat;
