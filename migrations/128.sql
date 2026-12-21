SET LOCAL search_path=assistant,public;

-- Keep a generated outline together even if a single step is edited later.
-- No retroactive ordering or dependencies are inferred for existing tasks.
ALTER TABLE chat_tasks ADD COLUMN plan_at timestamptz,
 ADD COLUMN plan_position smallint,
 ADD CHECK ((plan_at IS NULL) = (plan_position IS NULL) AND plan_position > 0);
-- Pin named contact lookups without persisting names, queries or notes.
CREATE TABLE contact_reads (
 attempt text NOT NULL REFERENCES inference_attempts ON DELETE CASCADE,
 person uuid NOT NULL, signature text NOT NULL, given_name boolean NOT NULL,
 PRIMARY KEY(attempt,person,given_name)
);
GRANT SELECT,INSERT ON contact_reads TO assistant_chat;
