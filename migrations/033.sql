SET LOCAL search_path=assistant,public;

-- A retry is an attempt at classifying evidence. It cannot replay a write.
ALTER TABLE connector_events
 ADD COLUMN retry_at timestamptz,
 ADD COLUMN failures integer NOT NULL DEFAULT 0;
CREATE INDEX connector_context ON connector_events(connector,account,resource_id,received_at DESC)
 WHERE reason='triage_context' AND body<>'';
