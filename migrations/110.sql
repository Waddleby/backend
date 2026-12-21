SET LOCAL search_path=assistant,public;

-- One independent checkpoint per MCP route. Gmail and Calendar can share
-- a grant, but never a cursor, failure budget or freshness timestamp.
CREATE TABLE mcp_polls (
 route text PRIMARY KEY,
 connector text NOT NULL,
 principal text NOT NULL,
 last_success timestamptz,
 next_check timestamptz NOT NULL,
 reason text NOT NULL,
 quiet_checks integer NOT NULL DEFAULT 0,
 failures integer NOT NULL DEFAULT 0,
 checkpoint jsonb NOT NULL DEFAULT '{}',
 revision text NOT NULL,
 lease uuid,
 lease_until timestamptz
);
GRANT SELECT,INSERT,UPDATE,DELETE ON mcp_polls TO assistant_chat;
