SET LOCAL search_path = assistant, public;

-- A staged upload is not history. Only the transaction inserting the owner
-- message may promote it. The original travels to the owner on demand.
CREATE TABLE chat_file_parts (
 id uuid NOT NULL,
 topic_id uuid NOT NULL REFERENCES topics,
 preview boolean NOT NULL,
 part int NOT NULL CHECK(part>=0 AND part<CASE WHEN preview THEN 6 ELSE 128 END),
 payload bytea NOT NULL CHECK(octet_length(payload) BETWEEN 1 AND 65536),
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(id,preview,part)
);
CREATE INDEX file_cleanup ON chat_file_parts(created_at);
CREATE TABLE chat_files (
 id uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,
 topic_id uuid NOT NULL REFERENCES topics,
 task_id uuid UNIQUE REFERENCES chat_tasks,
 revision bigint NOT NULL DEFAULT 1,
 name text NOT NULL CHECK(char_length(name) BETWEEN 1 AND 180),
 kind text NOT NULL CHECK(kind IN ('image','text','pdf','docx')),
 digest text NOT NULL CHECK(length(digest)=64),
 original bytea NOT NULL CHECK(octet_length(original) BETWEEN 1 AND 8388608),
 excerpt text NOT NULL CHECK(octet_length(excerpt)<=32768),
 preview bytea CHECK(octet_length(preview)<=393216),
 clipped boolean NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX file_history ON chat_files(topic_id,created_at DESC);
GRANT SELECT,INSERT,DELETE ON chat_file_parts TO assistant_chat;
GRANT SELECT,INSERT,UPDATE(task_id,revision) ON chat_files TO assistant_chat;
