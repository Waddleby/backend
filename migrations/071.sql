SET LOCAL search_path=assistant,public;

-- The reviewer can pick a current intersection. Keep only its fingerprint.
ALTER TABLE project_reviews ADD COLUMN focus text NOT NULL DEFAULT '';
GRANT UPDATE(focus) ON project_reviews TO assistant_chat;

-- Only the dated parts of current claims participate. No files, transcripts,
-- booking codes or lists of invitees enter another project's review.
CREATE VIEW project_dates AS
WITH material(topic_id,ref,label,first_day,last_day,was) AS (
 SELECT id,id,name,project_limits->>'start',project_limits->>'end',NULL::text FROM topics
 UNION ALL
 SELECT r.topic_id,r.id,r.resolved->>'title',left(r.resolved->>'start',10),left(r.resolved->>'end',10),
   CASE WHEN prev.topic_id=r.topic_id AND prev.status='superseded' AND p.seq>boundary.floor AND NOT p.private_input AND old.erased_at IS NULL
        THEN left(prev.resolved->>'start',10) END
 FROM project_records r JOIN messages m ON m.id=r.source_id JOIN chat_entries e ON e.message_id=m.id
 LEFT JOIN project_records prev ON prev.id=r.prior_id
 LEFT JOIN chat_entries p ON p.message_id=prev.source_id LEFT JOIN messages old ON old.id=prev.source_id
 CROSS JOIN LATERAL (SELECT coalesce(max(context_floor),0) AS floor FROM chat_memory b JOIN topics t ON t.id=b.chat_id
      WHERE t.is_chat OR b.chat_id IN (r.topic_id,m.topic_id)) boundary
 WHERE r.status='current' AND r.resolved->>'state' IN ('confirmed','paid') AND e.seq>boundary.floor
   AND NOT e.private_input AND NOT e.memory_command AND m.erased_at IS NULL
)
SELECT t.id AS topic,t.name AS title,d.ref AS id,d.label,d.first_day AS start,
       coalesce(nullif(d.last_day,''),d.first_day) AS finish,d.was
FROM material d JOIN topics t ON t.id=d.topic_id
WHERE t.in_workspace AND t.codex_visible AND t.state='active' AND t.is_chat=false AND coalesce(d.first_day,'')<>'';
GRANT SELECT ON project_dates TO assistant_chat;
