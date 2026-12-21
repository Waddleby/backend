-- Each conversation has an independently versioned notebook. The Main Chat
-- notebook is the owner's global one. Migration 003 kept its notes in JSON.
SET LOCAL search_path=assistant,public;
INSERT INTO chat_memory(chat_id) SELECT id FROM topics WHERE in_workspace ON CONFLICT DO NOTHING;
GRANT INSERT(chat_id) ON chat_memory TO assistant_chat;
CREATE TABLE memory_records (
  book uuid NOT NULL REFERENCES chat_memory(chat_id),
  id uuid NOT NULL,
  ref uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
  revision bigint NOT NULL CHECK (revision>0),
  body text NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 1024),
  category text NOT NULL DEFAULT 'general' CHECK(category IN
    ('general','travel','lodging','home','work','agenda','delivery','project')),
  disputed boolean NOT NULL DEFAULT false,
  origin text NOT NULL DEFAULT 'owner' CHECK(origin IN ('owner','assistant','inferred','suggestion')),
  after_seq bigint NOT NULL CHECK (after_seq>=0),
  observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  expires_at timestamptz,
  source_topic uuid REFERENCES topics,
  sources uuid[] NOT NULL DEFAULT '{}' CHECK(cardinality(sources)<=32),
  PRIMARY KEY(book,id)
);
CREATE INDEX memory_expiration ON memory_records(expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX memory_scope ON memory_records(book,category,after_seq);
CREATE INDEX memory_search ON memory_records USING gin(to_tsvector('simple',body));
CREATE INDEX memory_derived ON memory_records USING gin(sources);

-- Carry forward the original visibility cutoff and the owner's stable IDs.
INSERT INTO memory_records(book,id,revision,body,after_seq,observed_at)
SELECT m.chat_id,(n->>'id')::uuid,m.version,n->>'body',(n->>'after')::bigint,
       coalesce(msg.created_at,now()) + ord * interval '1 microsecond'
FROM chat_memory m CROSS JOIN LATERAL jsonb_array_elements(notes) WITH ORDINALITY a(n,ord)
LEFT JOIN messages msg ON msg.id=(n->>'id')::uuid AND msg.topic_id=m.chat_id;
ALTER TABLE chat_memory DROP COLUMN notes;

-- Enforce the turn boundary in SQL as well as at RPC time.
ALTER TABLE chat_entries ADD COLUMN private_input boolean NOT NULL DEFAULT false;
GRANT INSERT(private_input),UPDATE(private_input) ON chat_entries TO assistant_chat;

-- An invalidated source never gets re-learned. Keep only opaque identities.
CREATE TABLE memory_withdrawn (source uuid PRIMARY KEY);
-- One receipt per record made visible to an attempt. No queries or note text.
CREATE TABLE memory_reads (
  attempt text NOT NULL REFERENCES inference_attempts ON DELETE CASCADE,
  ref uuid NOT NULL,
  opened boolean NOT NULL DEFAULT false,
  PRIMARY KEY(attempt,ref)
);
CREATE INDEX memory_reads_ref ON memory_reads(ref) WHERE opened;
GRANT SELECT,INSERT,UPDATE,DELETE ON memory_records TO assistant_chat;
GRANT SELECT,INSERT ON memory_withdrawn TO assistant_chat;
GRANT SELECT,INSERT,UPDATE ON memory_reads TO assistant_chat;
