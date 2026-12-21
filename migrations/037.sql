SET LOCAL search_path=assistant,public;

-- One admission per row, including retries and subqueries. No prompt, result,
-- account name, provider token or free-form error belongs in this table.
CREATE TABLE inference_attempts (
 id text PRIMARY KEY CHECK(id ~ '^[0-9a-f]{32}$'),
 job_id uuid NOT NULL,
 kind text NOT NULL CHECK(kind IN ('chat','task','schedule','research','part','merge','connector','critical','triage')),
 lease_at timestamptz NOT NULL,
 started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 finished_at timestamptz,
 outcome text NOT NULL DEFAULT 'pending' CHECK(outcome IN ('pending','busy','unknown','returned','failed')),
 disposition text NOT NULL DEFAULT '' CHECK(disposition IN ('','committed','superseded','discarded','uncertain')),
 inputs jsonb NOT NULL,
 metrics jsonb NOT NULL DEFAULT '{}',
 recovered boolean NOT NULL DEFAULT false
);
CREATE INDEX inference_start ON inference_attempts(started_at);
CREATE INDEX inference_job ON inference_attempts(job_id,kind,started_at);
CREATE INDEX inference_unresolved ON inference_attempts(job_id,lease_at) WHERE disposition='';
GRANT SELECT,INSERT,UPDATE,DELETE ON inference_attempts TO assistant_chat;
