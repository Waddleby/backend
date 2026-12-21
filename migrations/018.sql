SET LOCAL search_path = assistant, public;

-- Keep only the latest selected state. A proposed change binds to the
-- resource version the owner was discussing, even across reconnects.
ALTER TABLE connector_accounts ADD COLUMN resources jsonb NOT NULL DEFAULT '[]';
ALTER TABLE connector_writes ADD COLUMN resource_version text NOT NULL DEFAULT '';
