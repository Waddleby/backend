SET LOCAL search_path=assistant,public;
-- One assessment per reviewed version. Never retain the procedure or prompt.
CREATE TABLE skill_feedback(
 skill_id uuid NOT NULL REFERENCES personal_skills ON DELETE CASCADE,
 rev bigint NOT NULL,
 helpful boolean NOT NULL,
 rated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(skill_id,rev)
);
GRANT SELECT,INSERT ON skill_feedback TO assistant_chat;
