SET LOCAL search_path=assistant,public;

-- The card of a running job. doing is what Pip says it is doing, in a few words
-- of its own, so it is only a description. tint is the main color of the page.
-- A private job had the owner's details or their hands on its page.
ALTER TABLE browser_runs
 ADD COLUMN doing text NOT NULL DEFAULT '' CHECK(char_length(doing)<=60),
 ADD COLUMN tint text NOT NULL DEFAULT '' CHECK(tint ~ '^(#[0-9a-f]{6})?$'),
 ADD COLUMN private boolean NOT NULL DEFAULT false,
 DROP CONSTRAINT browser_runs_waits_for_check,
 -- Nobody answered in time. The page is closed until the owner asks again.
 ADD CONSTRAINT browser_runs_waits_for_check CHECK(waits_for IN ('','answer','window','form','sending','again'));

-- Jobs where a form was sent can have been signed in, and nothing tells which.
UPDATE browser_runs r SET private=true WHERE EXISTS(SELECT FROM browser_steps WHERE run_id=r.id AND kind='send');
-- A picture that can show details of the owner never stands in for a later page.
ALTER TABLE browser_steps ADD COLUMN private boolean NOT NULL DEFAULT false;
UPDATE browser_steps s SET private=true WHERE n>=(SELECT min(n) FROM browser_steps WHERE run_id=s.run_id AND kind='send');

-- A document with the rest of a long result stays out of later prompts, also
-- after its job is deleted.
UPDATE chat_documents d SET source_kind='browser' WHERE EXISTS(SELECT FROM browser_messages WHERE message_id=d.message_id);

-- What the owner decided: an answer, or a form as it stood on the page. It never
-- has what they entered.
ALTER TABLE browser_messages ADD COLUMN decision jsonb CHECK(octet_length(decision::text)<=32768);

-- What a job found so far. It outlives a question, a takeover and the last step.
CREATE TABLE browser_findings(
 n bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 run_id uuid NOT NULL REFERENCES browser_runs ON DELETE CASCADE,
 body text NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 2048),
 link text NOT NULL CHECK(octet_length(link)<=2048),
 at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX browser_found ON browser_findings(run_id,n);
GRANT SELECT,INSERT ON browser_findings TO assistant_chat;

-- A job can use several tabs.
ALTER TABLE browser_steps ADD COLUMN tab text NOT NULL DEFAULT '' CHECK(char_length(tab)<=8);

-- Finished jobs go after 90 days, with everything above. Their results stay in the chat.
CREATE INDEX browser_old ON browser_runs(updated_at) WHERE state IN ('done','failed','stopped');
GRANT DELETE ON browser_runs TO assistant_chat;
