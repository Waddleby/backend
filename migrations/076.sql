SET LOCAL search_path=assistant,public;
ALTER TABLE chat_commitments
 ADD COLUMN success_test text NOT NULL DEFAULT '',
 ADD COLUMN waiting_on text NOT NULL DEFAULT '' CHECK(waiting_on IN ('','owner','pip','other')),
 ADD COLUMN blocker text NOT NULL DEFAULT '',
 ADD COLUMN next_step text NOT NULL DEFAULT '';

-- Keep current outcomes searchable without copying private sources to another topic.
ALTER VIEW owner_evidence RENAME TO prior_owner_evidence;
CREATE VIEW owner_evidence AS
WITH outcomes AS (
 SELECT 'outcomes'::text AS kind,'outcome/'||c.id AS source,c.topic_id,c.origin AS message_id,c.updated_at AS observed_at,
 c.state,c.title,concat_ws(' · ',nullif(c.success_test,''),CASE WHEN c.state IN ('due','waiting') THEN nullif(c.blocker,'') END,
 CASE WHEN c.state IN ('due','waiting') THEN nullif(c.next_step,'') END,nullif(c.evidence,'')) AS body,e.seq
 FROM chat_commitments c JOIN topics t ON c.topic_id=t.id
 JOIN messages m ON m.id=c.origin JOIN chat_entries e ON e.message_id=m.id
 WHERE (t.is_chat OR t.in_workspace AND t.codex_visible) AND t.state='active'
 AND NOT e.private_input AND NOT e.memory_command AND m.erased_at IS NULL AND m.call_id IS NULL
 AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id
 WHERE x.is_chat OR b.chat_id IN (c.topic_id,m.topic_id)),0)
)
SELECT * FROM prior_owner_evidence
UNION ALL SELECT *,sha256(convert_to(jsonb_build_array(topic_id,message_id,state,title,body)::text,'UTF8')) FROM outcomes;
GRANT SELECT ON owner_evidence TO assistant_chat;
