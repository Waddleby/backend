SET LOCAL search_path=assistant,public;

-- A direct Main Chat turn can consult a single named project. Each key is
-- a section the owner asked about. Store a fingerprint, never the result.
CREATE TABLE topic_consults (
    attempt text PRIMARY KEY REFERENCES inference_attempts ON DELETE CASCADE,
    topic_id uuid NOT NULL REFERENCES topics,
    sections jsonb NOT NULL,
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
GRANT SELECT,INSERT,UPDATE(sections) ON topic_consults TO assistant_chat;
