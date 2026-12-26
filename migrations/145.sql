SET LOCAL search_path=assistant,public;

-- Where upcoming appointments take place, only while the owner wants to hear
-- when to leave. Addresses stay here and never join the calendar inventory
-- that a model can read.
CREATE TABLE departures (
 account text NOT NULL,
 resource text NOT NULL,
 starts_at timestamptz NOT NULL,
 ends_at timestamptz NOT NULL,
 place text NOT NULL CHECK(char_length(place) BETWEEN 1 AND 240),
 leave_at timestamptz,
 misses smallint NOT NULL DEFAULT 0,
 next_check timestamptz NOT NULL DEFAULT now(),
 message_id uuid REFERENCES messages ON DELETE SET NULL,
 done boolean NOT NULL DEFAULT false,
 PRIMARY KEY(account,resource)
);
CREATE INDEX departures_message ON departures(message_id) WHERE message_id IS NOT NULL;
GRANT SELECT,INSERT,UPDATE,DELETE ON departures TO assistant_chat;
