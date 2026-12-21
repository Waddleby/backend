SET LOCAL search_path=assistant,public;

-- Text only. The owner activates a guide for one conversation.
CREATE TABLE personal_skills (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics,
 origin uuid NOT NULL UNIQUE REFERENCES messages,
 title text NOT NULL, body text NOT NULL,
 state text NOT NULL DEFAULT 'proposed' CHECK(state IN ('proposed','enabled','paused')),
 rev bigint NOT NULL DEFAULT 1,
 rating text NOT NULL DEFAULT '' CHECK(rating IN ('','helpful','missed'))
);
CREATE UNIQUE INDEX skill_name ON personal_skills(topic_id,lower(title));
CREATE TABLE skill_reads (
 attempt text REFERENCES inference_attempts ON DELETE CASCADE,
 skill_id uuid NOT NULL, rev bigint NOT NULL,
 PRIMARY KEY(attempt,skill_id)
);
GRANT SELECT,INSERT,UPDATE,DELETE ON personal_skills TO assistant_chat;
GRANT SELECT,INSERT ON skill_reads TO assistant_chat;
