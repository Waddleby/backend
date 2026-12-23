SET LOCAL search_path=assistant,public;

-- Pictures can arrive while the call is still running, before its record. The
-- row outlives a deleted picture so that a repeated upload cannot restore it.
CREATE TABLE call_pictures (
  id uuid PRIMARY KEY,
  call_id uuid NOT NULL,
  topic_id uuid NOT NULL REFERENCES topics,
  start_ms integer NOT NULL CHECK(start_ms BETWEEN 0 AND 86410000),
  reason text NOT NULL CHECK(reason IN ('handoff','asked','spoken','scene')),
  state text NOT NULL CHECK(state IN ('expected','stored','described','undescribed','deleted')),
  picture_key text,
  bytes integer NOT NULL DEFAULT 0 CHECK(bytes>=0),
  said text NOT NULL DEFAULT '' CHECK(octet_length(said)<=2048),
  description text NOT NULL DEFAULT '' CHECK(octet_length(description)<=900),
  tries smallint NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL DEFAULT now(),
  CHECK((picture_key IS NOT NULL)=(state IN ('stored','described','undescribed'))),
  CHECK((description<>'')=(state='described')),
  CHECK(state='stored' OR said='')
);
CREATE INDEX call_pictures_call ON call_pictures(call_id,start_ms);
CREATE INDEX call_pictures_waiting ON call_pictures(created_at) WHERE state='stored';
GRANT SELECT,INSERT,UPDATE(state,picture_key,bytes,said,description,tries) ON call_pictures TO assistant_chat;
ALTER TABLE voice_calls ADD COLUMN video_seconds integer NOT NULL DEFAULT 0 CHECK(video_seconds BETWEEN 0 AND 86400);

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
 UNION ALL SELECT input_key FROM program_runs
 UNION ALL SELECT result_key FROM program_runs WHERE result_key IS NOT NULL
 UNION ALL SELECT picture_key FROM call_pictures WHERE picture_key IS NOT NULL;

-- Search sees only the description. It follows the access of the call.
ALTER VIEW owner_evidence RENAME TO evidence_before_pictures;
CREATE VIEW owner_evidence AS
 SELECT * FROM evidence_before_pictures
 UNION ALL
 SELECT 'pictures','picture/'||p.id,m.topic_id,m.id,m.created_at,'seen',
   'Shown on camera at '||(p.start_ms/60000)||':'||lpad((p.start_ms/1000%60)::text,2,'0'),p.description,e.seq,
   sha256(convert_to(jsonb_build_array(p.id,m.topic_id,p.picture_key,p.description)::text,'UTF8'))
 FROM call_pictures p JOIN voice_calls c ON c.message_id=p.call_id JOIN messages m ON m.id=c.message_id
 JOIN topics t ON t.id=m.topic_id JOIN chat_entries e ON e.message_id=m.id
 WHERE p.state='described' AND m.modality='voice' AND m.erased_at IS NULL AND t.state='active'
   AND (t.is_chat OR t.in_workspace AND t.codex_visible)
   AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id
      WHERE x.is_chat OR b.chat_id=t.id),0);
GRANT SELECT ON owner_evidence TO assistant_chat;
