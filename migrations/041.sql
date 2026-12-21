SET LOCAL search_path = assistant, public;

-- A promise waits on a matching change or the clock. It never owns a turn.
CREATE TABLE chat_commitments (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    topic_id uuid NOT NULL REFERENCES topics,
    origin uuid NOT NULL REFERENCES messages,
    title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 240),
    due_at timestamptz NOT NULL,
    source text NOT NULL DEFAULT '',
    account text NOT NULL DEFAULT '',
    cue text NOT NULL DEFAULT '',
    CHECK ((source='' AND account='' AND cue='') OR
           (source<>'' AND account<>'' AND char_length(cue) BETWEEN 3 AND 160)),
    state text NOT NULL DEFAULT 'waiting' CHECK(state IN ('waiting','due','done','cancelled')),
    revision bigint NOT NULL DEFAULT 1,
    evidence_id uuid,
    notice_id uuid REFERENCES messages,
    evidence text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX commitment_deadlines ON chat_commitments(due_at) WHERE state='waiting';
CREATE INDEX commitment_matches ON chat_commitments(source,account) WHERE state IN ('waiting','due');
CREATE UNIQUE INDEX commitment_active ON chat_commitments(topic_id,lower(title)) WHERE state IN ('waiting','due');
GRANT SELECT,INSERT,UPDATE ON chat_commitments TO assistant_chat;
CREATE TABLE commitment_notices(
    message_id uuid PRIMARY KEY REFERENCES messages,
    commitment_id uuid NOT NULL REFERENCES chat_commitments,
    created_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT ON commitment_notices TO assistant_chat;
ALTER TABLE brief_items DROP CONSTRAINT brief_items_kind_check,
 ADD CHECK(kind IN ('schedule','event','approval','commitment'));
