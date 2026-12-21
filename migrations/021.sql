SET LOCAL search_path = assistant, public;
CREATE TABLE home_watches (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), account text NOT NULL,
 topic_id uuid NOT NULL REFERENCES topics, message_id uuid NOT NULL REFERENCES messages,
 title text NOT NULL, conditions text[] NOT NULL, hold_seconds int NOT NULL, cooldown int NOT NULL,
 expires timestamptz, paused boolean NOT NULL DEFAULT false, rev bigint NOT NULL DEFAULT 1,
 since timestamptz, checked timestamptz, fired boolean NOT NULL DEFAULT false, last_fire timestamptz
);
GRANT SELECT,INSERT,UPDATE,DELETE ON home_watches TO assistant_chat;
ALTER TABLE connector_events ADD COLUMN watch_id uuid;
GRANT UPDATE(watch_id) ON connector_events TO assistant_chat;
