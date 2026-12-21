SET LOCAL search_path=assistant,public;

-- seen_at is liveness. Only a successful provider read advances read_at.
ALTER TABLE connector_accounts
 ADD COLUMN read_at timestamptz,
 ADD COLUMN last_gap text NOT NULL DEFAULT '',
 ADD COLUMN gap_at timestamptz,
 ADD COLUMN gaps bigint NOT NULL DEFAULT 0;
CREATE INDEX pending_decisions ON chat_requests(created_at DESC,id DESC) WHERE state='pending';

-- A pending manifest contains identifiers, revisions and time only. The
-- matching snapshot is pinned until all expected SQL dispositions exist.
CREATE TABLE connector_sync (
 connector text NOT NULL REFERENCES connector_accounts,
 account text NOT NULL,
 cursor_value text NOT NULL DEFAULT '',
 next_cursor text NOT NULL DEFAULT '',
 expected jsonb NOT NULL DEFAULT '[]',
 read_at timestamptz NOT NULL,
 covered_from timestamptz,
 status text NOT NULL,
 filtered int NOT NULL,
 PRIMARY KEY (connector,account)
);
CREATE TABLE connector_exclusions (
 connector text NOT NULL,
 account text NOT NULL,
 remote_id text NOT NULL,
 reason text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (connector,account,remote_id)
);
CREATE TABLE retired_connectors (
 connector text NOT NULL,
 account text NOT NULL,
 retired_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (connector,account)
);
GRANT SELECT,INSERT,UPDATE,DELETE ON connector_sync,connector_exclusions,retired_connectors TO assistant_chat;
