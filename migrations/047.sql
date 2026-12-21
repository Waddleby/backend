SET LOCAL search_path=assistant,public;

-- Decisions can be evaluated after delivery, without retaining event bodies.
CREATE TABLE missed_updates (
 event_id uuid PRIMARY KEY REFERENCES connector_events ON DELETE CASCADE,
 connector text NOT NULL, account text NOT NULL, subject text NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX missed_subject ON missed_updates(connector,account,subject,recorded_at DESC);
GRANT SELECT, INSERT, DELETE ON missed_updates TO assistant_chat;
ALTER TABLE connector_events ADD COLUMN shadow_skip boolean NOT NULL DEFAULT false;
CREATE INDEX recent_trials ON connector_events(received_at DESC,id DESC) WHERE trial IS NOT NULL;
