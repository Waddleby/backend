SET LOCAL search_path=assistant,public;

-- Only typed, non-sensitive telemetry can train a local baseline. Raw ranges
-- have the same lifetime as unprocessed evidence, including superseded rows.
ALTER TABLE connector_events ADD COLUMN sample jsonb,
  ADD COLUMN cohort text NOT NULL DEFAULT '',
  ADD COLUMN pattern text NOT NULL DEFAULT '',
  ADD COLUMN examples integer NOT NULL DEFAULT 0,
  ADD COLUMN trial uuid;
CREATE FUNCTION clear_wake_sample() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.sample := NULL;
  NEW.cohort := '';
  RETURN NEW;
END $$;
CREATE TRIGGER clear_sample BEFORE UPDATE OF state ON connector_events
 FOR EACH ROW WHEN (NEW.state NOT IN ('queued','running')) EXECUTE FUNCTION clear_wake_sample();

CREATE TABLE wake_patterns (
  account text NOT NULL, resource text NOT NULL, slot smallint NOT NULL,
  stats jsonb NOT NULL, updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY(account,resource,slot)
);
CREATE INDEX wake_patterns_age ON wake_patterns(updated_at);
GRANT SELECT,INSERT,UPDATE,DELETE ON wake_patterns TO assistant_chat;
