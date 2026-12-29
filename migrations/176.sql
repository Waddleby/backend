SET LOCAL search_path=assistant,public;

-- Nobody expects the owner to react to this update soon, so it can wait for
-- others. Unset for everything unsure, and for what waits during the upgrade.
ALTER TABLE connector_events ADD COLUMN can_wait boolean NOT NULL DEFAULT false;
GRANT UPDATE(can_wait) ON connector_events TO assistant_chat;
