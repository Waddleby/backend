SET LOCAL search_path=assistant,public;

-- A recap can only inform a later occurrence after delivery. Its original
-- message, topic visibility and memory boundary are checked on every read.
CREATE TABLE meeting_history (
 run_id uuid PRIMARY KEY REFERENCES chat_schedule_runs ON DELETE CASCADE,
 series text NOT NULL, slot text NOT NULL UNIQUE,
 occurred timestamptz NOT NULL, notes jsonb NOT NULL
);
CREATE INDEX meeting_series ON meeting_history(series,occurred DESC);
GRANT SELECT,INSERT,DELETE ON meeting_history TO assistant_chat;
ALTER TABLE commitment_sources ADD COLUMN meeting_slot text NOT NULL DEFAULT '';
GRANT UPDATE(meeting_slot) ON commitment_sources TO assistant_chat;
CREATE INDEX meeting_commitments ON commitment_sources(meeting_slot) WHERE meeting_slot<>'';

-- Keep only time ranges, never a copy of a removed event or participant list.
CREATE TABLE released_windows (
 route text REFERENCES mcp_polls(route) ON DELETE CASCADE,
 principal text NOT NULL, revision text NOT NULL, resource text NOT NULL,
 starts timestamptz NOT NULL, ends timestamptz NOT NULL,
 PRIMARY KEY(route,resource)
);
GRANT SELECT,INSERT,UPDATE,DELETE ON released_windows TO assistant_chat;

ALTER TABLE opportunity_dismissals ADD COLUMN category text NOT NULL DEFAULT '';
GRANT DELETE ON opportunity_dismissals TO assistant_chat;


ALTER TABLE matter_reports ADD COLUMN requests_reply boolean NOT NULL DEFAULT false;

