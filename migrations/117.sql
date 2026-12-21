SET LOCAL search_path=assistant,public;

-- Learning events refer to live revisions. Forgetting a note or removing a
-- skill also removes its receipts, without a second copy of the owner's text.
ALTER TABLE memory_records ADD COLUMN lesson text NOT NULL DEFAULT ''
 CHECK(lesson IN ('','preference','correction','episode','opportunity')),
 ADD COLUMN recalled_at timestamptz;
CREATE TABLE learning_events(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 at timestamptz NOT NULL DEFAULT clock_timestamp(),
 note uuid REFERENCES memory_records(ref) ON DELETE CASCADE,
 skill uuid REFERENCES personal_skills(id) ON DELETE CASCADE,
 kind text NOT NULL,
 CHECK(num_nonnulls(note,skill)=1)
);
CREATE INDEX learning_notes ON learning_events(note);
CREATE INDEX learning_skills ON learning_events(skill);
GRANT SELECT,INSERT ON learning_events TO assistant_chat;
CREATE FUNCTION log_learning() RETURNS trigger LANGUAGE plpgsql SET search_path=assistant,public AS $$
BEGIN
 IF TG_TABLE_NAME='personal_skills' THEN
   IF EXISTS(SELECT FROM topics WHERE is_chat AND id=NEW.topic_id) THEN
     INSERT INTO learning_events(skill,kind) VALUES(NEW.id,'skill_'||CASE WHEN NEW.rating<>'' THEN NEW.rating ELSE NEW.state END);
   END IF;
 ELSIF EXISTS(SELECT FROM topics WHERE is_chat AND id=NEW.book)
   AND (NEW.lesson<>'' OR NEW.source_topic IS NULL OR NEW.source_topic=NEW.book)
   AND (NEW.lesson<>'' OR NEW.category NOT IN ('identity','about','communication','example_prefer','example_avoid'))
   AND (NEW.lesson<>'' OR NOT EXISTS(SELECT FROM messages m WHERE m.id=ANY(NEW.sources) AND m.topic_id<>NEW.book))
 THEN
   INSERT INTO learning_events(note,kind) VALUES(NEW.ref,CASE
     WHEN TG_OP='UPDATE' THEN 'shortened'
     WHEN NEW.disputed THEN 'suggested'
     WHEN NEW.origin='inferred' THEN 'inferred'
     WHEN NEW.lesson<>'' THEN 'confirmed'
     ELSE 'saved' END);
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER note_learning AFTER INSERT OR UPDATE OF concise_key ON memory_records FOR EACH ROW EXECUTE FUNCTION log_learning();
CREATE TRIGGER skill_learning AFTER INSERT OR UPDATE OF state,rating ON personal_skills FOR EACH ROW EXECUTE FUNCTION log_learning();

-- Checkpoints are immutable observations for one occurrence. Only a fresh,
-- explicit owner retry of the latest failed occurrence may consume them.
ALTER TABLE chat_schedule_runs ADD COLUMN checkpoints jsonb NOT NULL DEFAULT '{}',
 ADD COLUMN retries integer NOT NULL DEFAULT 0;
GRANT UPDATE(checkpoints,retries) ON chat_schedule_runs TO assistant_chat;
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
 UNION ALL SELECT value FROM chat_schedule_runs r CROSS JOIN LATERAL jsonb_each_text(r.checkpoints);

-- A closure review can revisit evidence used by a periodic review without
-- stealing the latter's lease or retaining the conversation text.
CREATE TABLE dream_sources(
 job_id uuid REFERENCES agent_jobs ON DELETE CASCADE,
 topic_id uuid NOT NULL REFERENCES topics,
 source uuid NOT NULL REFERENCES messages,
 PRIMARY KEY(job_id,source)
);
CREATE INDEX dreamed_source ON dream_sources(source);
GRANT SELECT,INSERT ON dream_sources TO assistant_chat;

ALTER TABLE chat_entries ADD COLUMN dream_hint boolean NOT NULL DEFAULT false;
GRANT UPDATE(dream_hint) ON chat_entries TO assistant_chat;
ALTER TABLE dream_sources ADD COLUMN start_at integer NOT NULL DEFAULT 1,
 ADD COLUMN chars integer NOT NULL DEFAULT 1024;
CREATE VIEW dream_material AS
 SELECT m.id source,m.topic_id,e.seq,m.created_at,m.author::text speaker,e.dream_hint,
  m.body || coalesce((SELECT string_agg(E'\nAnswered: '||q.answer,'' ORDER BY q.created_at)
   FROM chat_requests q WHERE q.message_id=m.id AND q.state='answered' AND q.proposal->>'tool'='ask_feedback'),'') body
 FROM messages m JOIN chat_entries e ON e.message_id=m.id JOIN topics t ON t.id=m.topic_id
 WHERE (t.is_chat OR t.in_workspace AND t.codex_visible)
 AND m.author IN ('owner','assistant') AND m.erased_at IS NULL AND m.modality='text' AND m.call_id IS NULL
 AND NOT e.private_input AND NOT e.memory_command AND (m.author='assistant' OR e.state='completed')
 AND NOT EXISTS (SELECT FROM memory_withdrawn w WHERE w.source=m.id OR w.source=m.reply_to)
 AND NOT EXISTS (SELECT FROM chat_entries p WHERE p.message_id=m.reply_to AND (p.private_input OR p.memory_command))
 AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat OR b.chat_id=m.topic_id),0);
GRANT SELECT ON dream_material TO assistant_chat;
