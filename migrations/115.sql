SET LOCAL search_path=assistant,public;

-- Calls have normal chat cursors but never enter the queue as owner requests.
CREATE TABLE voice_calls (
  message_id uuid PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
  transcript_key text NOT NULL,
  seconds integer NOT NULL CHECK(seconds BETWEEN 0 AND 86400),
  summary text NOT NULL CHECK(octet_length(summary) BETWEEN 1 AND 1024),
  summary_ready boolean NOT NULL DEFAULT false
);
GRANT SELECT, INSERT, UPDATE(summary,summary_ready) ON voice_calls TO assistant_chat;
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
 UNION ALL SELECT transcript_key FROM voice_calls;

ALTER VIEW owner_evidence RENAME TO evidence_before_calls;
CREATE VIEW owner_evidence AS
 SELECT * FROM evidence_before_calls
 UNION ALL
 SELECT 'calls','call/'||m.id,m.topic_id,m.id,m.created_at,'ended','Voice call',c.transcript_key,e.seq,
   sha256(convert_to(jsonb_build_array(m.id,m.topic_id,c.transcript_key)::text,'UTF8'))
 FROM voice_calls c JOIN messages m ON m.id=c.message_id
 JOIN topics t ON t.id=m.topic_id JOIN chat_entries e ON e.message_id=m.id
 WHERE m.modality='voice' AND m.erased_at IS NULL AND t.state='active'
   AND (t.is_chat OR t.in_workspace AND t.codex_visible)
   AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id
      WHERE x.is_chat OR b.chat_id=t.id),0);
GRANT SELECT ON owner_evidence TO assistant_chat;
