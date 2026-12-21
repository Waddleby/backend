SET LOCAL search_path=assistant,public;
ALTER TABLE people_projection ADD COLUMN guest text NOT NULL DEFAULT '';
CREATE TABLE contact_notes (
 id uuid PRIMARY KEY, note text NOT NULL CHECK (char_length(note)<=320), rev bigint NOT NULL
);
GRANT SELECT,INSERT,UPDATE ON contact_notes TO assistant_chat;


CREATE TABLE task_durations(
 task uuid PRIMARY KEY REFERENCES chat_tasks ON DELETE CASCADE,
 revision bigint NOT NULL, estimate int, actual int,
 CHECK(estimate BETWEEN 5 AND 240), CHECK(actual BETWEEN 5 AND 240)
);
GRANT SELECT,INSERT,UPDATE ON task_durations TO assistant_chat;


CREATE TABLE workflows(
 id uuid PRIMARY KEY, topic uuid NOT NULL REFERENCES topics ON DELETE CASCADE,
 steps jsonb NOT NULL CHECK(jsonb_array_length(steps) BETWEEN 2 AND 6),
 current_step int NOT NULL DEFAULT 0, state text NOT NULL DEFAULT 'active',
 rev bigint NOT NULL DEFAULT 1, created timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX one_workflow ON workflows(topic) WHERE state='active';
CREATE TABLE workflow_turns(
 origin uuid PRIMARY KEY REFERENCES chat_entries ON DELETE CASCADE,
 workflow uuid NOT NULL REFERENCES workflows ON DELETE CASCADE,
 step int NOT NULL, review uuid UNIQUE, outcome text, UNIQUE(workflow,step)
);
GRANT SELECT,INSERT,UPDATE ON workflows,workflow_turns TO assistant_chat;

