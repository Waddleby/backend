SET LOCAL search_path=assistant,public;

-- What an answer may cite is checked against its message and topic. Without
-- table statistics the planner expected one message in total, so it paired
-- every topic with every message before it looked at the evidence. These views
-- now start from the evidence and find each message by its key. OFFSET 0 keeps
-- the planner from reordering that. The rows and their rules stay the same.
CREATE OR REPLACE VIEW context_sources AS
WITH material(kind,source,topic_id,message_id,observed_at,state,title,body) AS (
 SELECT 'conversation','message/'||m.id,m.topic_id,m.id,m.created_at,'historical',m.author,m.body
 FROM messages m CROSS JOIN LATERAL (SELECT FROM chat_entries e WHERE e.message_id=m.id AND e.state='completed' OFFSET 0) sent
 WHERE m.author='owner'
 UNION ALL
 SELECT 'conversation','reply/'||m.id,m.topic_id,m.id,m.created_at,'historical','assistant',m.body
 FROM messages m CROSS JOIN LATERAL (
  SELECT FROM messages own JOIN chat_entries request ON request.message_id=own.id
  WHERE own.id=m.reply_to AND own.topic_id=m.topic_id AND own.author='owner' AND own.erased_at IS NULL
   AND request.state='completed' AND NOT request.memory_command AND NOT request.private_input
   AND request.seq>greatest((SELECT max(b.context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat),
    (SELECT b.context_floor FROM chat_memory b WHERE b.chat_id=m.topic_id),0)
  OFFSET 0) asked
 WHERE m.author='assistant'
 UNION ALL
 SELECT 'decisions','change/'||p.id,p.topic_id,p.message_id,p.created_at,
  CASE WHEN EXISTS(SELECT FROM project_changes n WHERE n.topic_id=p.topic_id AND lower(n.label)=lower(p.label)
   AND (n.created_at,n.id)>(p.created_at,p.id)) THEN 'superseded' ELSE 'recorded' END,p.label,p.detail
 FROM project_changes p
 UNION ALL
 SELECT 'decisions','option/'||o.id,l.topic_id,l.message_id,l.observed_at,o.state,l.title,
  concat_ws(' · ',o.label,(SELECT evidence->>'tradeoff' FROM option_reports WHERE option_id=o.id ORDER BY observed_at DESC,message_id DESC LIMIT 1))
 FROM shortlists l JOIN shortlist_options o ON o.list_id=l.id WHERE o.state IN ('selected','dismissed')
 UNION ALL
 SELECT 'documents','document/'||id,topic_id,message_id,coalesce(updated_at,created_at),
  CASE WHEN outdated THEN 'outdated' ELSE 'current' END,title,concat_ws(E'\n',nullif(decision,''),content_key)
 FROM chat_documents
 UNION ALL
 SELECT 'documents','edition/'||h.document_id||'/'||h.rev,d.topic_id,h.message_id,h.saved_at,'superseded',h.title,
  concat_ws(E'\n',nullif(h.decision,''),h.content_key)
 FROM document_history h JOIN chat_documents d ON d.id=h.document_id
 UNION ALL
 SELECT 'research','research/'||r.id,s.topic_id,r.message_id,r.started_at,
  CASE WHEN s.superseded OR s.cancelled THEN 'superseded' ELSE 'observed' END,r.detail,m.body
 FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id
 CROSS JOIN LATERAL (SELECT body FROM messages WHERE id=r.message_id OFFSET 0) m
 WHERE s.kind='research' AND r.outcome='delivered'
 UNION ALL
 SELECT 'records','record/'||id,topic_id,source_id,changed_at,status,resolved->>'title',
  concat_ws(' · ',resolved->>'kind',resolved->>'state',resolved->>'start',resolved->>'end',
   resolved->>'currency',resolved->>'total',resolved->>'milestone')
 FROM project_records WHERE status IN ('current','superseded')
), visible AS (
 SELECT f.*,seen.seq FROM material f CROSS JOIN LATERAL (
  SELECT e.seq FROM topics t,messages m,chat_entries e
  WHERE t.id=f.topic_id AND m.id=f.message_id AND e.message_id=f.message_id
   AND (t.is_chat OR t.in_workspace) AND t.state='active'
   AND m.erased_at IS NULL AND m.modality='text' AND m.call_id IS NULL
   AND NOT e.memory_command AND NOT e.private_input
   AND e.seq>greatest((SELECT max(b.context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat),
    (SELECT b.context_floor FROM chat_memory b WHERE b.chat_id=f.topic_id),
    (SELECT b.context_floor FROM chat_memory b WHERE b.chat_id=m.topic_id),0)
  OFFSET 0) seen
 UNION ALL
 SELECT 'topics','topic/'||id,id,NULL,last_activity_at,'active',name,concat_ws(' · ',status_line,goal),0
 FROM topics WHERE in_workspace AND state='active'
)
SELECT *,sha256(convert_to(jsonb_build_array(topic_id,message_id,state,title,body)::text,'UTF8')) AS signature
FROM visible;

CREATE OR REPLACE VIEW prior_owner_evidence AS
WITH decisions(kind,source,topic_id,message_id,observed_at,state,title,body) AS (
 SELECT 'alerts','notice/'||n.source_id,m.topic_id,m.id,n.decided_at,n.outcome,
  coalesce(e.connector,CASE WHEN s.project_review THEN 'Project review' ELSE s.kind END,n.kind),
  concat_ws(' · ',replace(nullif(n.reason,''),'_',' '),'assessment '||nullif(n.policy->>'classification',''),
   'rule '||replace(nullif(n.policy->>'rule',''),'_',' '),'preference '||nullif(n.policy->>'preference',''),
   CASE WHEN n.policy->>'quiet'='true' THEN 'during quiet hours' END,
   CASE WHEN n.outcome='deferred' AND n.released_at IS NOT NULL THEN 'included in a brief' END,nullif(e.explanation,''),
   CASE WHEN n.outcome='deferred' AND n.released_at IS NOT NULL AND n.message_id=m.id THEN coalesce(r.detail,e.mail_sender,e.resource_id)
    ELSE left(split_part(m.body,E'\n',1),200) END)
 FROM notice_decisions n
 LEFT JOIN connector_events e ON e.id=n.source_id AND n.kind='event'
 LEFT JOIN chat_schedule_runs r ON r.id=n.source_id AND n.kind IN ('schedule','reminder')
 LEFT JOIN chat_schedules s ON s.id=r.schedule_id
 LEFT JOIN chat_requests req ON req.id=n.source_id AND n.kind IN ('approval','booking')
 CROSS JOIN LATERAL (SELECT id,topic_id,body FROM messages
  WHERE id=coalesce(e.message_id,r.message_id,req.message_id,n.message_id) OFFSET 0) m
 WHERE n.outcome IN ('delivered','deferred') AND n.message_id IS NOT NULL
  AND (n.kind NOT IN ('schedule','reminder') OR s.topic_id=m.topic_id)
  AND (n.kind NOT IN ('approval','booking') OR req.topic_id=m.topic_id)
  AND (n.kind<>'event' OR EXISTS(SELECT FROM connector_accounts a WHERE a.id=e.connector AND a.account=e.account AND e.topic_id=m.topic_id))
 UNION ALL
 SELECT 'recommendations','quote/'||o.id||'/'||r.message_id,l.topic_id,r.message_id,r.observed_at,
  CASE WHEN r.message_id<>l.message_id THEN 'superseded' ELSE o.state END,l.title,
  concat_ws(' · ',o.label,r.evidence->>'tradeoff',r.evidence->>'quote',l.basis,r.evidence->>'availability',
   r.evidence->>'start',r.evidence->>'end',r.evidence->>'source')
 FROM shortlists l JOIN shortlist_options o ON o.list_id=l.id JOIN option_reports r ON r.option_id=o.id
 UNION ALL
 SELECT 'decisions','request/'||r.id,r.topic_id,r.message_id,r.resolved_at,r.state,'Your feedback',
  concat_ws(' · ',left(r.proposal->>'detail',180),left(r.answer,320))
 FROM chat_requests r WHERE r.response_seq IS NOT NULL AND r.resolved_at IS NOT NULL AND r.proposal->>'tool'='ask_feedback'
), visible AS (
 SELECT d.*,seen.seq FROM decisions d CROSS JOIN LATERAL (
  SELECT coalesce(answer.response_seq,e.seq) AS seq FROM topics t CROSS JOIN messages m
  JOIN chat_entries e ON e.message_id=m.id
  LEFT JOIN chat_requests answer ON answer.message_id=m.id AND d.source='request/'||answer.id
  WHERE t.id=d.topic_id AND m.id=d.message_id AND m.topic_id=d.topic_id
   AND (t.is_chat OR t.in_workspace) AND t.state='active'
   AND m.erased_at IS NULL AND m.modality='text' AND m.call_id IS NULL
   AND NOT e.memory_command AND NOT e.private_input
   AND e.seq>greatest((SELECT max(b.context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat),
    (SELECT b.context_floor FROM chat_memory b WHERE b.chat_id=d.topic_id),0)
  OFFSET 0) seen
)
SELECT * FROM context_sources
UNION ALL
SELECT *,sha256(convert_to(jsonb_build_array(topic_id,message_id,state,title,body)::text,'UTF8')) FROM visible;

CREATE OR REPLACE VIEW evidence_before_choices AS
WITH outcomes AS (
 SELECT 'outcomes'::text AS kind,'outcome/'||c.id AS source,c.topic_id,c.origin AS message_id,c.updated_at AS observed_at,c.state,c.title,
  concat_ws(' · ',nullif(c.success_test,''),CASE WHEN c.state IN ('due','waiting') THEN nullif(c.blocker,'') END,
   CASE WHEN c.state IN ('due','waiting') THEN nullif(c.next_step,'') END,nullif(c.evidence,'')) AS body,seen.seq
 FROM chat_commitments c CROSS JOIN LATERAL (
  SELECT e.seq FROM topics t,messages m,chat_entries e
  WHERE t.id=c.topic_id AND m.id=c.origin AND e.message_id=c.origin
   AND (t.is_chat OR t.in_workspace) AND t.state='active' AND NOT e.private_input AND NOT e.memory_command
   AND m.erased_at IS NULL AND m.call_id IS NULL
   AND e.seq>greatest((SELECT max(b.context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat),
    (SELECT b.context_floor FROM chat_memory b WHERE b.chat_id=c.topic_id),
    (SELECT b.context_floor FROM chat_memory b WHERE b.chat_id=m.topic_id),0)
  OFFSET 0) seen
)
SELECT * FROM prior_owner_evidence
UNION ALL
SELECT *,sha256(convert_to(jsonb_build_array(topic_id,message_id,state,title,body)::text,'UTF8')) FROM outcomes;

CREATE OR REPLACE VIEW evidence_before_calls AS
SELECT * FROM evidence_before_choices
UNION ALL
SELECT 'decisions','feedback/'||o.id,l.topic_id,l.message_id,o.feedback_at,o.outcome,l.title||' · '||o.label,
 concat_ws(' · ',o.state,o.outcome,o.reason),o.feedback_seq,
 sha256(convert_to(jsonb_build_array(l.topic_id,l.message_id,o.id,o.feedback_rev)::text,'UTF8'))
FROM shortlist_options o JOIN shortlists l ON l.id=o.list_id CROSS JOIN LATERAL (
 SELECT FROM topics t,messages m,chat_entries e
 WHERE t.id=l.topic_id AND m.id=l.message_id AND e.message_id=l.message_id
  AND t.in_workspace AND t.state='active' AND m.erased_at IS NULL AND m.call_id IS NULL
  AND NOT e.private_input AND NOT e.memory_command
  AND o.feedback_seq>greatest((SELECT max(b.context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat),
   (SELECT b.context_floor FROM chat_memory b WHERE b.chat_id=l.topic_id),0)
 OFFSET 0) seen
WHERE o.outcome<>'' AND o.state<>'open';
