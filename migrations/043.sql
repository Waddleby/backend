SET LOCAL search_path = assistant, public;

-- The operator declares expected connectors even before the first sync.
-- Keep health independent of provider accounts, credentials and model calls.
CREATE TABLE connection_health (
 source text PRIMARY KEY CHECK(source IN ('homeassistant','google','github','linear','notion')),
 enabled_at timestamptz NOT NULL DEFAULT now(),
 status text NOT NULL DEFAULT 'starting' CHECK(status IN ('starting','online','offline','read_failed','delayed','partial')),
 incident uuid UNIQUE,
 since timestamptz,
 recovered_at timestamptz,
 reported_at timestamptz,
 CHECK ((incident IS NULL)=(since IS NULL))
);
CREATE TABLE connection_notices (
 incident uuid PRIMARY KEY, source text NOT NULL, message_id uuid REFERENCES messages, created_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,UPDATE,DELETE ON connection_health TO assistant_chat;
GRANT SELECT,INSERT,UPDATE ON connection_notices TO assistant_chat;
ALTER TABLE brief_items DROP CONSTRAINT brief_items_kind_check,
 ADD CHECK(kind IN ('schedule','event','approval','commitment','connection'));
