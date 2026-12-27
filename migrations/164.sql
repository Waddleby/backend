SET LOCAL search_path=assistant,public;

-- The messages before a Slack event, to understand what it refers to. Keep
-- them only until the event is assessed, like the rest of the pending text.
ALTER TABLE connector_events ADD COLUMN earlier jsonb CHECK(octet_length(earlier::text)<=32768);
CREATE OR REPLACE FUNCTION clear_wake_sample() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.sample := NULL;
  NEW.cohort := '';
  NEW.prior_state := '';
  NEW.earlier := NULL;
  RETURN NEW;
END $$;
