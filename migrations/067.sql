SET LOCAL search_path=assistant,public;

-- Resolve on demand from the source records. A receipt stores no query or
-- excerpt. Each tool call and the final commit see the same withdrawal rules.
CREATE TABLE context_reads (
 attempt text NOT NULL REFERENCES inference_attempts ON DELETE CASCADE,
 ref uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
 source text NOT NULL,
 signature bytea NOT NULL,
 excerpt_start integer NOT NULL CHECK(excerpt_start>=1),
 opened boolean NOT NULL DEFAULT false,
 PRIMARY KEY(attempt,source)
);
GRANT SELECT,INSERT,UPDATE(opened,excerpt_start) ON context_reads TO assistant_chat;

-- Identifiers are private to the worker. Main Chat can find a project title,
-- never the conversation, files or history of another topic.
CREATE VIEW context_sources AS
WITH material(kind,source,topic_id,message_id,observed_at,state,title,body) AS (
 SELECT 'conversation', 'message/'||m.id,m.topic_id,m.id,m.created_at,
        'historical',m.author::text,m.body
 FROM messages m JOIN chat_entries e ON e.message_id=m.id
 WHERE m.author='owner' AND e.state='completed'
 UNION ALL
 SELECT 'conversation','reply/'||m.id,m.topic_id,m.id,m.created_at,'historical','assistant',m.body
 FROM messages m JOIN messages own ON own.id=m.reply_to AND own.topic_id=m.topic_id
 JOIN chat_entries request ON request.message_id=own.id
 WHERE m.author='assistant' AND own.author='owner' AND own.erased_at IS NULL
   AND request.state='completed' AND NOT request.memory_command AND NOT request.private_input
   AND request.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics t ON t.id=b.chat_id WHERE t.is_chat OR b.chat_id=m.topic_id),0)
 UNION ALL
 SELECT 'decisions','change/'||p.id,p.topic_id,p.message_id,p.created_at,
        CASE WHEN EXISTS (SELECT FROM project_changes n WHERE n.topic_id=p.topic_id
            AND lower(n.label)=lower(p.label) AND (n.created_at,n.id)>(p.created_at,p.id))
            THEN 'superseded' ELSE 'recorded' END,p.label,p.detail FROM project_changes p
 UNION ALL
 SELECT 'decisions','option/'||o.id,l.topic_id,l.message_id,l.observed_at,o.state,
        l.title,concat_ws(' · ',o.label,(SELECT evidence->>'tradeoff' FROM option_reports
          WHERE option_id=o.id ORDER BY observed_at DESC,message_id DESC LIMIT 1))
 FROM shortlists l JOIN shortlist_options o ON o.list_id=l.id WHERE o.state IN ('selected','dismissed')
 UNION ALL
 SELECT 'documents','document/'||id,topic_id,message_id,coalesce(updated_at,created_at),
        CASE WHEN outdated THEN 'outdated' ELSE 'current' END,title,concat_ws(E'\n',nullif(decision,''),body)
 FROM chat_documents
 UNION ALL
 SELECT 'documents','edition/'||h.document_id||'/'||h.rev,d.topic_id,h.message_id,h.saved_at,
        'superseded',h.title,concat_ws(E'\n',nullif(h.decision,''),h.body)
 FROM document_history h JOIN chat_documents d ON d.id=h.document_id
 UNION ALL
 SELECT 'research','research/'||r.id,s.topic_id,r.message_id,r.started_at,
        CASE WHEN s.superseded OR s.cancelled THEN 'superseded' ELSE 'observed' END,r.detail,m.body
 FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id JOIN messages m ON m.id=r.message_id
 WHERE s.kind='research' AND r.outcome='delivered'
 UNION ALL
 SELECT 'records','record/'||id,topic_id,source_id,changed_at,status,resolved->>'title',
        concat_ws(' · ',resolved->>'kind',resolved->>'state',resolved->>'start',resolved->>'end',
                 resolved->>'currency',resolved->>'total',resolved->>'milestone')
 FROM project_records WHERE status IN ('current','superseded')
), visible AS (
 SELECT f.*,e.seq FROM material f JOIN messages m ON m.id=f.message_id
 JOIN chat_entries e ON e.message_id=f.message_id JOIN topics t ON t.id=f.topic_id
 WHERE (t.is_chat OR (t.in_workspace AND t.codex_visible)) AND t.state='active'
   AND m.erased_at IS NULL AND m.modality='text' AND m.call_id IS NULL
   AND NOT e.memory_command AND NOT e.private_input
   AND e.seq>coalesce((SELECT max(b.context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id
                        WHERE x.is_chat OR b.chat_id IN (f.topic_id,m.topic_id)),0)
 UNION ALL
 SELECT 'topics','topic/'||id,id,NULL,last_activity_at,'active',name,concat_ws(' · ',status_line,goal),0
 FROM topics WHERE in_workspace AND codex_visible AND state='active'
)
SELECT *,sha256(convert_to(jsonb_build_array(topic_id,message_id,state,title,body)::text,'UTF8')) AS signature
FROM visible;
GRANT SELECT ON context_sources TO assistant_chat;
