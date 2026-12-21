SET LOCAL search_path=assistant,public;
-- Triage is separate from the agent lease. Direct wakes can never join a batch.
ALTER TABLE connector_events
 ADD COLUMN critical boolean NOT NULL DEFAULT false,
 ADD COLUMN triage text NOT NULL DEFAULT '',
 ADD COLUMN triage_at timestamptz,
 ADD COLUMN triage_tokens integer NOT NULL DEFAULT 0,
 ADD COLUMN triage_vote text NOT NULL DEFAULT '',
 ADD CONSTRAINT critical_direct CHECK (NOT critical OR (priority AND triage='direct'));
CREATE INDEX connector_direct ON connector_events(received_at) WHERE critical AND state='queued';
CREATE INDEX triage_usage ON connector_events(triage_at) WHERE triage_tokens>0;
