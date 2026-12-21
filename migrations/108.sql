SET LOCAL search_path=assistant,public;

-- Projection supplied by the account's own authenticated adapter.
ALTER TABLE connector_accounts ADD COLUMN owner_context jsonb NOT NULL DEFAULT '{}'
    CHECK (jsonb_typeof(owner_context)='object');
-- Keep the owner's selected morning plan distinct across renames and pauses.
ALTER TABLE brief_plans ADD COLUMN morning boolean NOT NULL DEFAULT false;
GRANT UPDATE(morning) ON brief_plans TO assistant_chat;
