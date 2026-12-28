SET LOCAL search_path=assistant,public;

-- One job for the shared browser. The message that started it shows its card.
-- Pages and cookies stay with the browser. Only what Pip did is kept here.
CREATE TABLE browser_runs(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics,
 message_id uuid NOT NULL REFERENCES messages,
 title text NOT NULL CHECK(char_length(title) BETWEEN 1 AND 96),
 goal text NOT NULL CHECK(octet_length(goal) BETWEEN 1 AND 4096),
 state text NOT NULL DEFAULT 'queued' CHECK(state IN ('queued','running','waiting','done','stopped','failed')),
 -- Waits for an answer, or for the owner to give the window back.
 waits_for text NOT NULL DEFAULT '' CHECK(waits_for IN ('','answer','window')),
 question_id uuid REFERENCES messages,
 step text NOT NULL DEFAULT '' CHECK(char_length(step)<=160),
 link text NOT NULL DEFAULT '' CHECK(octet_length(link)<=2048),
 report text NOT NULL DEFAULT '' CHECK(octet_length(report)<=8192),
 rev bigint NOT NULL DEFAULT 1 CHECK(rev>0),
 claimed_at timestamptz,
 renewed_at timestamptz,
 CHECK((claimed_at IS NOT NULL)=(state='running')),
 -- The browser has forgotten the pages of this run.
 closed boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);
-- Two runs at once would compete for one screen and one plan.
CREATE UNIQUE INDEX browser_running ON browser_runs(state) WHERE state='running';
CREATE INDEX browser_open ON browser_runs(created_at) WHERE NOT closed;
CREATE INDEX browser_topic ON browser_runs(topic_id,updated_at);

-- What the owner added after the start. The agent confirms each one.
CREATE TABLE browser_notes(
 n bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 run_id uuid NOT NULL REFERENCES browser_runs ON DELETE CASCADE,
 body text NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4096),
 seen boolean NOT NULL DEFAULT false
);
CREATE INDEX browser_unseen ON browser_notes(run_id) WHERE NOT seen;

CREATE TABLE browser_steps(
 run_id uuid NOT NULL REFERENCES browser_runs ON DELETE CASCADE,
 n integer NOT NULL CHECK(n>0),
 kind text NOT NULL CHECK(char_length(kind) BETWEEN 1 AND 16),
 state text NOT NULL CHECK(state IN ('done','failed')),
 label text NOT NULL CHECK(char_length(label)<=120),
 site text NOT NULL CHECK(char_length(site)<=253),
 box jsonb,
 picture_key text,
 at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(run_id,n)
);
CREATE INDEX browser_pictures ON browser_steps(at) WHERE picture_key IS NOT NULL;

-- The worker says that it can reach a browser. Without a recent sign no
-- conversation is offered one.
CREATE TABLE browser_service(
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 seen_at timestamptz NOT NULL
);
GRANT SELECT,INSERT,UPDATE ON browser_runs,browser_notes,browser_steps,browser_service TO assistant_chat;

-- The browsing agent asks these. They read a conversation for one detail.
ALTER TABLE side_questions ADD COLUMN fact boolean NOT NULL DEFAULT false;

ALTER TABLE inference_attempts DROP CONSTRAINT inference_attempts_kind_check,
 ADD CONSTRAINT inference_attempts_kind_check CHECK(kind IN
 ('chat','task','schedule','research','part','merge','connector','critical','triage','route','investigate',
  'worker','reflection','morning','meeting','preparation','browse'));

CREATE OR REPLACE VIEW content_files(key) AS
 SELECT identity_key FROM chat_automation
 UNION ALL SELECT content_key FROM memory_records
 UNION ALL SELECT content_key FROM personal_skills
 UNION ALL SELECT content_key FROM chat_documents
 UNION ALL SELECT content_key FROM document_history
 UNION ALL SELECT 'attachments/'||digest||'.bin' FROM chat_files
 UNION ALL SELECT preview_key FROM chat_files WHERE preview_key IS NOT NULL
 UNION ALL SELECT excerpt_key FROM chat_files
 UNION ALL SELECT concise_key FROM memory_records WHERE concise_key IS NOT NULL
 UNION ALL SELECT transcript_key FROM voice_calls
 UNION ALL SELECT value FROM chat_schedule_runs r CROSS JOIN LATERAL jsonb_each_text(r.checkpoints)
 UNION ALL SELECT picture_key FROM call_pictures WHERE picture_key IS NOT NULL
 UNION ALL SELECT picture_key FROM browser_steps WHERE picture_key IS NOT NULL;
