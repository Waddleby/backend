SET LOCAL search_path = assistant, public;
ALTER TABLE connector_events ADD COLUMN priority boolean NOT NULL DEFAULT false,
 ADD COLUMN group_size smallint NOT NULL DEFAULT 0;
CREATE INDEX queued_resource ON connector_events(connector,account,resource_id,observed_at DESC)
 WHERE state='queued' AND resource_id<>'';

CREATE TABLE delivery_rules (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), connector text NOT NULL REFERENCES connector_accounts,
 account text NOT NULL, scope text NOT NULL CHECK(scope IN ('all','updates','repairs')),
 delivery text NOT NULL CHECK(delivery IN ('brief','sunday','important','important_sunday')),
 rev bigint NOT NULL DEFAULT 1, UNIQUE(connector,account,scope)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON delivery_rules TO assistant_chat;

ALTER TABLE topics ADD COLUMN goal text NOT NULL DEFAULT '',
 ADD COLUMN next_step text NOT NULL DEFAULT '', ADD COLUMN blocker text NOT NULL DEFAULT '';
GRANT UPDATE(goal,next_step,blocker) ON topics TO assistant_chat;

-- Only references and revision bindings survive classification. Provider
-- titles remain in their original snapshots and are never used as a command.
ALTER TABLE connector_events ADD COLUMN related_issue text, ADD COLUMN related_version text,
 ADD COLUMN related_owner text;
GRANT UPDATE(related_issue,related_version,related_owner) ON connector_events TO assistant_chat;
