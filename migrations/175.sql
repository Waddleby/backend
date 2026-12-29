SET LOCAL search_path=assistant,public;

-- What keeps Pip from thinking, since when, and when to ask the provider again.
-- An empty scope is the whole plan, otherwise the one role whose model is
-- missing or refused. A row without "since" is over and only remembers the last notice.
CREATE TABLE model_outages (
 scope text PRIMARY KEY CHECK(scope IN ('','pip','robin','wren','kite','owl','lark','jay')),
 problem text NOT NULL CHECK(problem IN ('limit','sign_in','model','refused','outage','rate','agent')),
 since timestamptz,
 next_try timestamptz NOT NULL,
 -- Whose work failed. Only that role can show that it is over.
 role text NOT NULL,
 -- A probe got an answer, so real work may try. How often it was refused then.
 trying boolean NOT NULL DEFAULT false,
 refusals integer NOT NULL DEFAULT 0,
 resets_at timestamptz,
 -- The current notice, the problem it names, and when it went out.
 message_id uuid REFERENCES messages,
 told text NOT NULL DEFAULT '',
 told_at timestamptz
);
GRANT SELECT,INSERT,UPDATE ON model_outages TO assistant_chat;

-- The update waited because of an outage. It keeps its text for longer.
ALTER TABLE connector_events ADD COLUMN held_at timestamptz;
GRANT UPDATE(held_at) ON connector_events TO assistant_chat;
-- How often a job or a schedule met a provider that failed only for it.
ALTER TABLE agent_jobs ADD COLUMN failures integer NOT NULL DEFAULT 0;
ALTER TABLE chat_schedules ADD COLUMN failures integer NOT NULL DEFAULT 0;
GRANT UPDATE(failures) ON agent_jobs,chat_schedules TO assistant_chat;
