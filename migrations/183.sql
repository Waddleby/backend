SET LOCAL search_path=assistant,public;

-- Nobody expects the owner to react to this update soon, so it waits for others
-- until this time at the latest. Unset for what is addressed to the owner, for
-- everything unsure, and for what waits during the upgrade.
ALTER TABLE connector_events ADD COLUMN check_by timestamptz;
GRANT UPDATE(check_by) ON connector_events TO assistant_chat;
