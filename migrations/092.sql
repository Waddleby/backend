SET LOCAL search_path=assistant,public;

-- Keep the text transcript usable by older clients. Existing briefs have no structured snapshot.
ALTER TABLE chat_briefs ADD COLUMN content jsonb,
 DROP CONSTRAINT chat_briefs_period_check,
 ADD CONSTRAINT chat_briefs_period_check CHECK(period IN ('morning','evening','meeting','custom'));

CREATE TABLE brief_plans (
 id uuid PRIMARY KEY,
 topic_id uuid NOT NULL REFERENCES topics ON DELETE CASCADE,
 title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 80),
 at_local text NOT NULL CHECK (at_local ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'),
 days text[] NOT NULL CHECK (cardinality(days) BETWEEN 1 AND 7),
 sections text[] NOT NULL CHECK (cardinality(sections) BETWEEN 1 AND 6),
 tomorrow boolean NOT NULL,
 next_at timestamptz,
 rev bigint NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX brief_names ON brief_plans(topic_id,lower(title));
CREATE INDEX brief_due ON brief_plans(next_at) WHERE next_at IS NOT NULL;
GRANT SELECT, INSERT, UPDATE, DELETE ON brief_plans TO assistant_chat;
