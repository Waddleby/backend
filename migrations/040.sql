-- A private job is neither a conversation lease nor a connector command.
-- Its parent owns the one user-visible reply. No new service or login.
SET LOCAL search_path = assistant, public;
ALTER TABLE inference_attempts DROP CONSTRAINT inference_attempts_kind_check,
 ADD CONSTRAINT inference_attempts_kind_check CHECK(kind IN
 ('chat','task','schedule','research','part','merge','connector','critical','triage','route','investigate',
  'worker','reflection','morning','meeting','preparation'));

-- Isolate escalations from routine investigations in the same batch.
ALTER TABLE connector_events ADD COLUMN conflicting_evidence boolean NOT NULL DEFAULT false;

CREATE TABLE agent_jobs (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 job_key text NOT NULL UNIQUE,
 topic_id uuid NOT NULL REFERENCES topics,
 parent_id uuid REFERENCES agent_jobs,
 origin_id uuid REFERENCES messages,
 kind text NOT NULL CHECK (kind IN ('worker','reflection','morning','meeting','preparation')),
 state text NOT NULL DEFAULT 'queued' CHECK(state IN ('queued','running','waiting','ready','done','cancelled','failed')),
 objective text NOT NULL DEFAULT '',
 routing_label text NOT NULL DEFAULT '',
 fact text NOT NULL DEFAULT '',
 section text NOT NULL DEFAULT '',
 refs uuid[] NOT NULL DEFAULT '{}',
 CHECK(cardinality(refs)<=CASE WHEN section='' THEN 3 ELSE 32 END),
 depth smallint NOT NULL DEFAULT 0 CHECK(depth BETWEEN 0 AND 2),
 CHECK ((parent_id IS NULL)=(depth=0)),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 inputs jsonb NOT NULL DEFAULT '{}',
 version text NOT NULL DEFAULT '',
 result text NOT NULL DEFAULT '',
 claimed_at timestamptz,
 CHECK ((claimed_at IS NOT NULL)=(state='running')),
 ready_at timestamptz NOT NULL DEFAULT now(),
 due_at timestamptz,
 expires_at timestamptz NOT NULL DEFAULT now()+interval '7 days',
 updated_at timestamptz NOT NULL DEFAULT now(),
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX private_expiry ON agent_jobs(expires_at) WHERE state<>'cancelled';
CREATE INDEX private_ready ON agent_jobs(ready_at,id) WHERE state='queued';
CREATE INDEX private_lease ON agent_jobs(claimed_at) WHERE state='running';
CREATE INDEX private_parent ON agent_jobs(parent_id);
CREATE INDEX private_topic ON agent_jobs(topic_id,kind,state);
CREATE INDEX private_due ON agent_jobs(due_at) WHERE state IN ('queued','running','ready');
CREATE TABLE agent_signals (
 job_id uuid NOT NULL REFERENCES agent_jobs ON DELETE CASCADE,
 revision bigint NOT NULL,
 sender text NOT NULL CHECK(sender IN ('parent','child','event','owner')),
 body text NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 8192),
 PRIMARY KEY(job_id,revision)
);
-- A wake is durable until the speaker accepts it into the current turn or
-- claims it independently. Silent reports never create a message.
CREATE TABLE agent_callbacks (
 message_id uuid PRIMARY KEY REFERENCES messages,
 job_id uuid NOT NULL REFERENCES agent_jobs,
 revision bigint NOT NULL,
 action text NOT NULL CHECK(action IN ('wake_parent','ask_owner','propose_action')),
 question_id uuid UNIQUE REFERENCES messages,
 body text NOT NULL,
 UNIQUE(job_id,revision)
);
GRANT SELECT,INSERT,UPDATE ON agent_jobs TO assistant_chat;
GRANT SELECT,INSERT,DELETE ON agent_signals TO assistant_chat;
GRANT SELECT,INSERT,UPDATE(body,question_id) ON agent_callbacks TO assistant_chat;

-- No prose in the read receipts. At commit a speaker must still have
-- authority to use the exact report that it opened in this attempt.
CREATE TABLE report_reads (
  attempt text NOT NULL REFERENCES inference_attempts ON DELETE CASCADE,
  job_id uuid NOT NULL REFERENCES agent_jobs ON DELETE CASCADE,
  revision bigint NOT NULL,
  PRIMARY KEY(attempt,job_id)
);
GRANT SELECT,INSERT ON report_reads TO assistant_chat;


-- Store only which revision was considered. A crash or a decision to
-- abstain cannot turn an old conversation into a recurring model bill.
CREATE TABLE reflection_sources (
 source uuid PRIMARY KEY, job_id uuid NOT NULL REFERENCES agent_jobs,
 topic_id uuid NOT NULL REFERENCES topics
);
CREATE INDEX reflection_job ON reflection_sources(job_id);
GRANT SELECT,INSERT ON reflection_sources TO assistant_chat;


ALTER TABLE chat_briefs DROP CONSTRAINT chat_briefs_period_check,
 ADD CONSTRAINT chat_briefs_period_check CHECK(period IN ('morning','evening','meeting'));
CREATE TABLE meeting_notices (
 slot text PRIMARY KEY,
 message_id uuid NOT NULL UNIQUE REFERENCES messages,
 account text NOT NULL, resource text NOT NULL, version text NOT NULL,
 starts_at timestamptz NOT NULL, published_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT ON meeting_notices TO assistant_chat;
