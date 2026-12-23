SET LOCAL search_path=assistant,public;

-- A side question never becomes a message unless the owner keeps it. It lives
-- only while its panel is open, so it stays out of the write-ahead log and is
-- cleared by a database crash. A closed row holds no text. It refuses a question
-- that was still on its way when the owner closed the panel.
CREATE UNLOGGED TABLE side_questions (
 id uuid PRIMARY KEY,
 panel uuid NOT NULL,
 topic_id uuid NOT NULL REFERENCES topics ON DELETE CASCADE,
 question text NOT NULL CHECK(octet_length(question)<=16384),
 answer text NOT NULL DEFAULT '' CHECK(octet_length(answer)<=131072),
 state text NOT NULL DEFAULT 'queued' CHECK(state IN ('queued','running','done','failed','closed')),
 kept boolean NOT NULL DEFAULT false,
 retried boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 ready_at timestamptz NOT NULL DEFAULT now(),
 claimed_at timestamptz,
 expires_at timestamptz NOT NULL DEFAULT now()+interval '1 hour'
);
CREATE INDEX side_panel ON side_questions(panel,created_at);
-- One panel asks one question at a time.
CREATE UNIQUE INDEX side_pending ON side_questions(panel) WHERE state IN ('queued','running');
GRANT SELECT,INSERT,UPDATE,DELETE ON side_questions TO assistant_chat;
